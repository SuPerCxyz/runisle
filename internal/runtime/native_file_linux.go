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

type nativeFileRequest struct {
	nativeHostOwner
	Ref      Ref
	Transfer guestarchive.FileRequest
}

type nativeFileResponse struct {
	File  GuestFile
	Error *Error
}

type nativeArtifactRequest struct {
	nativeHostOwner
	Ref      Ref
	Transfer guestarchive.ArtifactRangeRequest
}

type nativeArtifactResponse struct {
	Artifact *guestarchive.ArtifactRangeReceipt
	Error    *Error
}

func validateArtifactReceipt(q guestarchive.ArtifactRangeRequest, receipt guestarchive.ArtifactRangeReceipt) error {
	if !q.Valid() || receipt.Path != q.Path || receipt.Size < 0 || receipt.Size > guestarchive.MaxSandboxArtifactBytes ||
		!guestarchive.ValidDigest(receipt.Version) || receipt.Length < 0 {
		return nativeUnknown()
	}
	if q.Limit == 0 {
		if receipt.Offset != 0 || receipt.Length != 0 {
			return nativeUnknown()
		}
		return nil
	}
	if q.Offset > receipt.Size || receipt.Offset != q.Offset || receipt.Version != q.Version ||
		receipt.Length != min(q.Limit, receipt.Size-q.Offset) {
		return nativeUnknown()
	}
	return nil
}

// artifactRangeRPC checks Guest capability before sending the range request.
// Each call is bounded by nativeguest.ArchiveTimeout and reads only the range.
func (n *Native) artifactRangeRPC(ctx context.Context, ref Ref, q guestarchive.ArtifactRangeRequest, destination io.Writer) (guestarchive.ArtifactRangeReceipt, error) {
	if !q.Valid() || q.Limit > 0 && destination == nil {
		return guestarchive.ArtifactRangeReceipt{}, invalidTransfer()
	}
	ctx, cancel := context.WithTimeout(ctx, nativeguest.ArchiveTimeout)
	defer cancel()
	probe, err := n.guest(ctx, ref, nativeguest.Request{Action: "ready", Tag: nativeguest.ArtifactRangeV1})
	if err != nil {
		return guestarchive.ArtifactRangeReceipt{}, err
	}
	if probe.Ready == nil || probe.Ready.Incarnation != ref.ID || !probe.Ready.ProtectedFiles {
		return guestarchive.ArtifactRangeReceipt{}, nativeProblem("UNSUPPORTED_CAPABILITY", "The Native Guest does not support protected file transfer.", 422)
	}
	if !probe.Ready.LargeArtifacts {
		return guestarchive.ArtifactRangeReceipt{}, nativeProblem("UNSUPPORTED_CAPABILITY", "The Native Guest Agent does not support large artifact range reads. Rebuild and encapsulate the image with the updated Guest Agent.", 422)
	}
	response, err := n.guestCall(ctx, ref, nativeguest.Request{Action: "artifact_range", Incarnation: ref.ID, Artifact: &q}, nil, destination)
	if err != nil {
		return guestarchive.ArtifactRangeReceipt{}, err
	}
	if response.Artifact == nil {
		return guestarchive.ArtifactRangeReceipt{}, nativeUnknown()
	}
	receipt := *response.Artifact
	if err := validateArtifactReceipt(q, receipt); err != nil {
		return guestarchive.ArtifactRangeReceipt{}, err
	}
	return receipt, nil
}

func (n *Native) StatArtifactFile(ctx context.Context, ref Ref, path string) (guestarchive.ArtifactFileInfo, error) {
	q := guestarchive.ArtifactRangeRequest{Path: path}
	if !q.Valid() {
		return guestarchive.ArtifactFileInfo{}, invalidTransfer()
	}
	receipt, err := n.artifactRangeRPC(ctx, ref, q, nil)
	if err != nil {
		return guestarchive.ArtifactFileInfo{}, err
	}
	return guestarchive.ArtifactFileInfo{Path: receipt.Path, Size: receipt.Size, Version: receipt.Version}, nil
}

func (n *Native) ReadArtifactRange(ctx context.Context, ref Ref, path, version string, offset, limit int64, destination io.Writer) (guestarchive.ArtifactRangeReceipt, error) {
	q := guestarchive.ArtifactRangeRequest{Path: path, Offset: offset, Limit: limit, Version: version}
	if !q.Valid() || destination == nil {
		return guestarchive.ArtifactRangeReceipt{}, invalidTransfer()
	}
	return n.artifactRangeRPC(ctx, ref, q, destination)
}

func fileUpload(path, key string, expected *string, content []byte) guestarchive.FileRequest {
	tag := ""
	if key != "" && len(key) <= 128 {
		tag = guestarchive.FileDigest([]byte(key))
	}
	return guestarchive.FileRequest{Path: path, Tag: tag, ExpectSHA256: expected, Size: int64(len(content)), TransferSHA256: guestarchive.FileDigest(content)}
}

func (n *Native) ReadFile(ctx context.Context, ref Ref, path string, offset, limit int) (GuestFile, error) {
	return n.guestFile(ctx, ref, guestarchive.FileRequest{Path: path, Offset: offset, Limit: limit}, nil)
}
func (n *Native) WriteFile(ctx context.Context, ref Ref, path, key string, expected *string, content []byte) (GuestFile, error) {
	return n.guestFile(ctx, ref, fileUpload(path, key, expected, content), bytes.NewReader(content))
}

func (n *Native) guestFile(ctx context.Context, ref Ref, q guestarchive.FileRequest, body io.Reader) (GuestFile, error) {
	if !q.Valid() || (q.Tag != "") != (body != nil) {
		return GuestFile{}, invalidTransfer()
	}
	ctx, cancel := context.WithTimeout(ctx, nativeguest.ArchiveTimeout)
	defer cancel()
	// Refuse older guests before sending the body. These versions cannot
	// enforce directory and link restrictions on the original read/write RPC.
	probe, err := n.guest(ctx, ref, nativeguest.Request{Action: "ready"})
	if err != nil {
		return GuestFile{}, err
	}
	if probe.Ready == nil || probe.Ready.Incarnation != ref.ID || !probe.Ready.ProtectedFiles {
		return GuestFile{}, nativeProblem("UNSUPPORTED_CAPABILITY", "The Native Guest does not support protected file transfer.", 422)
	}
	response, err := n.guestCall(ctx, ref, nativeguest.Request{Action: "file_transfer", Incarnation: ref.ID, FileTransfer: &q}, body, nil)
	if err != nil {
		return GuestFile{}, err
	}
	return GuestFile(*response.File), nil
}

// A file response is one bounded metadata frame followed by an exact raw
// byte range. Neither the control-plane JSON limit nor MaxFrame is enlarged.
func receiveNativeFile(reader io.Reader, q guestarchive.FileRequest, result *GuestFile) error {
	if !q.Valid() || result.Path != q.Path || result.Size < 0 || result.Size > guestarchive.MaxArtifactFileBytes ||
		!guestarchive.ValidDigest(result.SHA256) || len(result.Content) != 0 {
		return nativeUnknown()
	}
	if q.Tag != "" {
		if result.Size != q.Size || result.SHA256 != q.TransferSHA256 || result.Truncated {
			return nativeUnknown()
		}
		return nil
	}
	start := min(int64(q.Offset), result.Size)
	end := min(start+int64(q.Limit), result.Size)
	if result.Truncated != (end < result.Size) {
		return nativeUnknown()
	}
	data := make([]byte, end-start)
	if _, err := io.ReadFull(reader, data); err != nil {
		return nativeUnknown()
	}
	if start == 0 && end == result.Size && guestarchive.FileDigest(data) != result.SHA256 {
		return nativeUnknown()
	}
	result.Content = data
	return nil
}

func (n *Native) serveArtifactRange(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	deadline := time.Now().Add(nativeguest.ArchiveTimeout + 2*time.Second)
	if controller.SetReadDeadline(deadline) != nil || controller.SetWriteDeadline(deadline) != nil {
		http.Error(w, "artifact range deadline unavailable", http.StatusServiceUnavailable)
		return
	}
	reader := bufio.NewReader(http.MaxBytesReader(w, r.Body, nativeguest.MaxFrame))
	var request nativeArtifactRequest
	if err := nativeguest.ReadFrame(reader, &request, nativeguest.MaxFrame); err != nil || !request.Transfer.Valid() || !n.matchesHost(request.nativeHostOwner) {
		http.Error(w, "invalid artifact range request", http.StatusBadRequest)
		return
	}
	var data bytes.Buffer
	var destination io.Writer
	if request.Transfer.Limit > 0 {
		destination = &data
	}
	receipt, err := n.artifactRangeRPC(r.Context(), request.Ref, request.Transfer, destination)
	var response nativeArtifactResponse
	if err != nil {
		if !errors.As(err, &response.Error) {
			response.Error = nativeUnknown()
		}
	} else {
		response.Artifact = &receipt
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	encodeErr := json.NewEncoder(w).Encode(response)
	if encodeErr == nil && err == nil && data.Len() > 0 {
		_, _ = w.Write(data.Bytes())
	}
}

func (n *Native) serveFileTransfer(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	deadline := time.Now().Add(nativeguest.ArchiveTimeout + 2*time.Second)
	if controller.SetReadDeadline(deadline) != nil || controller.SetWriteDeadline(deadline) != nil {
		http.Error(w, "file transfer deadline unavailable", http.StatusServiceUnavailable)
		return
	}
	reader := bufio.NewReader(http.MaxBytesReader(w, r.Body, guestarchive.MaxArtifactFileBytes+nativeguest.MaxFrame))
	var request nativeFileRequest
	if err := nativeguest.ReadFrame(reader, &request, nativeguest.MaxFrame); err != nil || !request.Transfer.Valid() || !n.matchesHost(request.nativeHostOwner) {
		http.Error(w, "invalid file request", http.StatusBadRequest)
		return
	}
	q := request.Transfer
	var input io.Reader
	data, err := io.ReadAll(io.LimitReader(reader, q.Size+1))
	if err != nil || int64(len(data)) != q.Size || q.Tag != "" && guestarchive.FileDigest(data) != q.TransferSHA256 {
		http.Error(w, "invalid file body", http.StatusBadRequest)
		return
	}
	if q.Tag != "" {
		input = bytes.NewReader(data)
	}
	result, err := n.guestFile(r.Context(), request.Ref, q, input)
	var response nativeFileResponse
	if err != nil {
		if !errors.As(err, &response.Error) {
			response.Error = nativeUnknown()
		}
	} else {
		response.File = result
		response.File.Content = nil
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if err := json.NewEncoder(w).Encode(response); err == nil && len(result.Content) != 0 {
		_, _ = w.Write(result.Content)
	}
}

func (c *NativeClient) ReadFile(ctx context.Context, ref Ref, path string, offset, limit int) (GuestFile, error) {
	return c.transferFile(ctx, ref, guestarchive.FileRequest{Path: path, Offset: offset, Limit: limit}, nil)
}
func (c *NativeClient) WriteFile(ctx context.Context, ref Ref, path, key string, expected *string, content []byte) (GuestFile, error) {
	return c.transferFile(ctx, ref, fileUpload(path, key, expected, content), content)
}

func (c *NativeClient) artifactRangeHTTP(ctx context.Context, ref Ref, q guestarchive.ArtifactRangeRequest, destination io.Writer) (guestarchive.ArtifactRangeReceipt, error) {
	if !q.Valid() || q.Limit > 0 && destination == nil {
		return guestarchive.ArtifactRangeReceipt{}, invalidTransfer()
	}
	request := nativeArtifactRequest{c.owner(), ref, q}
	var meta bytes.Buffer
	if err := json.NewEncoder(&meta).Encode(request); err != nil || meta.Len() > nativeguest.MaxFrame {
		return guestarchive.ArtifactRangeReceipt{}, invalidTransfer()
	}
	ctx, cancel := context.WithTimeout(ctx, nativeguest.ArchiveTimeout+2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://native-host/artifact-range", &meta)
	if err != nil {
		return guestarchive.ArtifactRangeReceipt{}, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = int64(meta.Len())
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return guestarchive.ArtifactRangeReceipt{}, nativeUnknown()
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return guestarchive.ArtifactRangeReceipt{}, nativeProblem("UNSUPPORTED_CAPABILITY", "The Native Host does not support artifact range reads.", 422)
	}
	if resp.StatusCode != http.StatusOK {
		return guestarchive.ArtifactRangeReceipt{}, nativeUnknown()
	}
	reader := bufio.NewReader(resp.Body)
	var response nativeArtifactResponse
	if err := nativeguest.ReadFrame(reader, &response, nativeguest.MaxFrame); err != nil {
		return guestarchive.ArtifactRangeReceipt{}, nativeUnknown()
	}
	if response.Error != nil {
		return guestarchive.ArtifactRangeReceipt{}, response.Error
	}
	if response.Artifact == nil {
		return guestarchive.ArtifactRangeReceipt{}, nativeUnknown()
	}
	receipt := *response.Artifact
	if err := validateArtifactReceipt(q, receipt); err != nil {
		return guestarchive.ArtifactRangeReceipt{}, err
	}
	if receipt.Length > 0 {
		if _, err := io.CopyN(destination, reader, receipt.Length); err != nil {
			return guestarchive.ArtifactRangeReceipt{}, nativeUnknown()
		}
	}
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		return guestarchive.ArtifactRangeReceipt{}, nativeUnknown()
	}
	return receipt, nil
}

func (c *NativeClient) StatArtifactFile(ctx context.Context, ref Ref, path string) (guestarchive.ArtifactFileInfo, error) {
	q := guestarchive.ArtifactRangeRequest{Path: path}
	if !q.Valid() {
		return guestarchive.ArtifactFileInfo{}, invalidTransfer()
	}
	receipt, err := c.artifactRangeHTTP(ctx, ref, q, nil)
	if err != nil {
		return guestarchive.ArtifactFileInfo{}, err
	}
	return guestarchive.ArtifactFileInfo{Path: receipt.Path, Size: receipt.Size, Version: receipt.Version}, nil
}

func (c *NativeClient) ReadArtifactRange(ctx context.Context, ref Ref, path, version string, offset, limit int64, destination io.Writer) (guestarchive.ArtifactRangeReceipt, error) {
	q := guestarchive.ArtifactRangeRequest{Path: path, Offset: offset, Limit: limit, Version: version}
	if !q.Valid() || destination == nil {
		return guestarchive.ArtifactRangeReceipt{}, invalidTransfer()
	}
	return c.artifactRangeHTTP(ctx, ref, q, destination)
}
func (c *NativeClient) transferFile(ctx context.Context, ref Ref, q guestarchive.FileRequest, body []byte) (GuestFile, error) {
	if !q.Valid() || int64(len(body)) != q.Size {
		return GuestFile{}, invalidTransfer()
	}
	request := nativeFileRequest{c.owner(), ref, q}
	var meta bytes.Buffer
	if err := json.NewEncoder(&meta).Encode(request); err != nil || meta.Len() > nativeguest.MaxFrame {
		return GuestFile{}, invalidTransfer()
	}
	ctx, cancel := context.WithTimeout(ctx, nativeguest.ArchiveTimeout+2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://native-host/file-transfer", io.MultiReader(&meta, bytes.NewReader(body)))
	if err != nil {
		return GuestFile{}, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = int64(meta.Len() + len(body))
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return GuestFile{}, nativeUnknown()
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return GuestFile{}, nativeProblem("UNSUPPORTED_CAPABILITY", "The Native Host does not support protected file transfer.", 422)
	}
	if resp.StatusCode != http.StatusOK {
		return GuestFile{}, nativeUnknown()
	}
	reader := bufio.NewReader(resp.Body)
	var response nativeFileResponse
	if err := nativeguest.ReadFrame(reader, &response, nativeguest.MaxFrame); err != nil {
		return GuestFile{}, nativeUnknown()
	}
	if response.Error != nil {
		return GuestFile{}, response.Error
	}
	if err := receiveNativeFile(reader, q, &response.File); err != nil {
		return GuestFile{}, err
	}
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		return GuestFile{}, nativeUnknown()
	}
	return response.File, nil
}
