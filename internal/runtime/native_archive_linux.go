package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"runisle/internal/guestarchive"
	"runisle/internal/nativeguest"
)

type nativeArchiveRequest struct {
	nativeHostOwner
	Ref    Ref
	Import *guestarchive.Receipt      `json:",omitempty"`
	Export *nativeguest.ArchiveExport `json:",omitempty"`
}

type nativeArchiveResponse struct {
	Archive *guestarchive.Receipt
	Error   *Error
}

func (n *Native) verifyArchiveWriter(ref Ref, binding guestarchive.Binding, importing bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	vm := n.vms[ref.ID]
	if vm == nil || ref.ID != ref.CreationKey {
		return nativeMissing()
	}
	owner := vm.workspace
	if owner == nil || n.workspaceEpoch[owner.writerKey()] != binding.LeaseEpoch ||
		!owner.Binding.Matches(binding) || importing && owner.Binding != binding {
		return nativeProblem("SYNC_CONFLICT", "The archive does not match this Native writer.", 409)
	}
	return nil
}

func (n *Native) ImportWorkspace(ctx context.Context, ref Ref, archive guestarchive.Receipt, source io.Reader) (guestarchive.Receipt, error) {
	if !archive.Valid() || source == nil {
		return guestarchive.Receipt{}, nativeProblem("INVALID_ARGUMENT", "The Workspace archive descriptor is invalid.", 400)
	}
	if err := n.verifyArchiveWriter(ref, archive.Binding, true); err != nil {
		return guestarchive.Receipt{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, nativeguest.ArchiveTimeout)
	defer cancel()
	response, err := n.guestCall(ctx, ref, nativeguest.Request{Action: "workspace_import", Import: &archive}, source, nil)
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	return *response.Archive, nil
}

func (n *Native) ExportWorkspace(ctx context.Context, ref Ref, binding guestarchive.Binding, paths []string, destination io.Writer) (guestarchive.Receipt, error) {
	return n.exportWorkspace(ctx, ref, nativeguest.ArchiveExport{Binding: binding, Paths: paths}, destination)
}

func (n *Native) ExportWorkspaceCheckpoint(ctx context.Context, ref Ref, binding guestarchive.Binding, selection guestarchive.CheckpointSelection, destination io.Writer) (guestarchive.Receipt, error) {
	return n.exportWorkspace(ctx, ref, nativeguest.ArchiveExport{Binding: binding, Checkpoint: &selection}, destination)
}

func (n *Native) exportWorkspace(ctx context.Context, ref Ref, export nativeguest.ArchiveExport, destination io.Writer) (guestarchive.Receipt, error) {
	if !export.Binding.Valid() || destination == nil {
		return guestarchive.Receipt{}, nativeProblem("INVALID_ARGUMENT", "The Workspace export descriptor is invalid.", 400)
	}
	if err := n.verifyArchiveWriter(ref, export.Binding, false); err != nil {
		return guestarchive.Receipt{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, nativeguest.ArchiveTimeout)
	defer cancel()
	request := nativeguest.Request{Action: "workspace_export", Export: &export}
	response, err := n.guestCall(ctx, ref, request, nil, destination)
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	return *response.Archive, nil
}

func (n *Native) serveArchive(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	deadline := time.Now().Add(nativeguest.ArchiveTimeout + 2*time.Second)
	if controller.SetReadDeadline(deadline) != nil || controller.SetWriteDeadline(deadline) != nil {
		http.Error(w, "archive deadline unavailable", http.StatusServiceUnavailable)
		return
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, guestarchive.MaxSize+nativeguest.MaxFrame))
	var request nativeArchiveRequest
	if err := nativeguest.ReadFrame(body, &request, nativeguest.MaxFrame); err != nil || (request.Import == nil) == (request.Export == nil) ||
		!n.matchesHost(request.nativeHostOwner) {
		http.Error(w, "invalid archive request", http.StatusBadRequest)
		return
	}
	var receipt guestarchive.Receipt
	var err error
	w.Header().Set("Content-Type", "application/octet-stream")
	if request.Import != nil {
		receipt, err = n.ImportWorkspace(r.Context(), request.Ref, *request.Import, body)
	} else {
		chunks := nativeguest.ArchiveWriter{Writer: w}
		receipt, err = n.exportWorkspace(r.Context(), request.Ref, *request.Export, chunks)
		if stopErr := chunks.End(); stopErr != nil {
			return
		}
	}
	var response nativeArchiveResponse
	if err == nil {
		response.Archive = &receipt
	} else if !errors.As(err, &response.Error) {
		response.Error = nativeUnknown()
	}
	_ = json.NewEncoder(w).Encode(response)
}

func (c *NativeClient) ImportWorkspace(ctx context.Context, ref Ref, archive guestarchive.Receipt, source io.Reader) (guestarchive.Receipt, error) {
	if !archive.Valid() || source == nil {
		return guestarchive.Receipt{}, nativeProblem("INVALID_ARGUMENT", "The Workspace archive descriptor is invalid.", 400)
	}
	return c.archive(ctx, nativeArchiveRequest{Ref: ref, Import: &archive}, source, nil)
}

func (c *NativeClient) ExportWorkspace(ctx context.Context, ref Ref, binding guestarchive.Binding, paths []string, destination io.Writer) (guestarchive.Receipt, error) {
	return c.exportWorkspace(ctx, ref, nativeguest.ArchiveExport{Binding: binding, Paths: paths}, destination)
}

func (c *NativeClient) ExportWorkspaceCheckpoint(ctx context.Context, ref Ref, binding guestarchive.Binding, selection guestarchive.CheckpointSelection, destination io.Writer) (guestarchive.Receipt, error) {
	return c.exportWorkspace(ctx, ref, nativeguest.ArchiveExport{Binding: binding, Checkpoint: &selection}, destination)
}

func (c *NativeClient) exportWorkspace(ctx context.Context, ref Ref, export nativeguest.ArchiveExport, destination io.Writer) (guestarchive.Receipt, error) {
	if !export.Binding.Valid() || destination == nil {
		return guestarchive.Receipt{}, nativeProblem("INVALID_ARGUMENT", "The Workspace export descriptor is invalid.", 400)
	}
	return c.archive(ctx, nativeArchiveRequest{Ref: ref, Export: &export}, nil, destination)
}

func (c *NativeClient) archive(ctx context.Context, request nativeArchiveRequest, source io.Reader, destination io.Writer) (guestarchive.Receipt, error) {
	request.nativeHostOwner = c.owner()
	var zero guestarchive.Receipt
	ctx, cancel := context.WithTimeout(ctx, nativeguest.ArchiveTimeout+2*time.Second)
	defer cancel()
	var metadata bytes.Buffer
	if err := json.NewEncoder(&metadata).Encode(request); err != nil || metadata.Len() > nativeguest.MaxFrame {
		return zero, nativeProblem("INVALID_ARGUMENT", "The Workspace transfer metadata exceeds the wire limit.", 400)
	}
	var input io.Reader = &metadata
	size := int64(metadata.Len())
	if request.Import != nil {
		input = io.MultiReader(&metadata, io.LimitReader(source, request.Import.Size))
		size += request.Import.Size
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://native-host/archive", input)
	if err != nil {
		return zero, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = size
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return zero, nativeUnknown()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return zero, nativeUnknown()
	}
	reader := bufio.NewReader(resp.Body)
	var archiveSize int64
	var archiveDigest string
	if destination != nil {
		archiveSize, archiveDigest, err = nativeguest.ReceiveArchive(reader, destination)
		if err != nil {
			return zero, nativeUnknown()
		}
	}
	var response nativeArchiveResponse
	if err := nativeguest.ReadFrame(reader, &response, nativeguest.MaxFrame); err != nil {
		return zero, nativeUnknown()
	}
	if response.Error != nil {
		return zero, response.Error
	}
	if response.Archive == nil || !response.Archive.Valid() ||
		(request.Import != nil && *request.Import != *response.Archive) ||
		(request.Export != nil && (request.Export.Binding != response.Archive.Binding ||
			archiveSize != response.Archive.Size || archiveDigest != response.Archive.SHA256)) {
		return zero, nativeUnknown()
	}
	return *response.Archive, nil
}
