package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"runisle/internal/guestarchive"
)

const e2bWorkspaceHelper = "/opt/runisle/bin/runisle-workspace"

var (
	_ GuestFiles                  = (*E2B)(nil)
	_ GuestArtifactReader         = (*E2B)(nil)
	_ WorkspaceImporter           = (*E2B)(nil)
	_ WorkspaceExporter           = (*E2B)(nil)
	_ WorkspaceCheckpointExporter = (*E2B)(nil)
)

// E2B keeps the bounded 8 MiB legacy helper. Large artifact range reads are
// rejected explicitly rather than silently truncating at 8 MiB.
func (*E2B) StatArtifactFile(context.Context, Ref, string) (guestarchive.ArtifactFileInfo, error) {
	return guestarchive.ArtifactFileInfo{}, &Error{Code: "UNSUPPORTED_CAPABILITY", Message: "The E2B runtime does not support large artifact range reads.", Status: http.StatusUnprocessableEntity, NotDispatched: true}
}

func (*E2B) ReadArtifactRange(context.Context, Ref, string, string, int64, int64, io.Writer) (guestarchive.ArtifactRangeReceipt, error) {
	return guestarchive.ArtifactRangeReceipt{}, &Error{Code: "UNSUPPORTED_CAPABILITY", Message: "The E2B runtime does not support large artifact range reads.", Status: http.StatusUnprocessableEntity, NotDispatched: true}
}

type e2bWorkspaceTransfer struct {
	provider *E2B
	sandbox  e2bInstance
	data     string
	request  string
}

func (e *E2B) AllowsGuestWorkspace() bool { return e.helperHash != "" }

func (e *E2B) workspaceTransfer(ctx context.Context, ref Ref, kind, extension string) (e2bWorkspaceTransfer, error) {
	if !e.AllowsGuestWorkspace() {
		return e2bWorkspaceTransfer{}, &Error{Code: "UNSUPPORTED_CAPABILITY", Message: "The E2B template has no pinned Workspace helper.", Status: 422, NotDispatched: true}
	}
	sandbox, err := e.owned(ctx, ref)
	if err != nil {
		return e2bWorkspaceTransfer{}, err
	}
	base := "/tmp/runisle-" + kind + "-" + rand.Text()
	return e2bWorkspaceTransfer{provider: e, sandbox: sandbox, data: base + extension, request: base + ".json"}, nil
}

func (t e2bWorkspaceTransfer) run(ctx context.Context, action string, request, receipt any) error {
	metadata, err := json.Marshal(request)
	if err != nil || len(metadata) > 2<<20 {
		return invalidTransfer()
	}
	if err := t.provider.uploadStaged(ctx, t.sandbox, t.request, int64(len(metadata)), bytes.NewReader(metadata)); err != nil {
		return err
	}
	exit, err := t.provider.startProcess(ctx, t.sandbox, Command{Executable: e2bWorkspaceHelper,
		Args: []string{action, t.data, t.request}, Directory: "/workspace", Timeout: time.Minute})
	if err != nil {
		return err
	}
	if exit.Code != 0 {
		diagnostic := strings.TrimSpace(exit.Stderr)
		switch {
		case (action == "read-safe" || action == "write-safe") && diagnostic == "workspace transfer failed: invalid workspace operation":
			return &Error{Code: "UNSUPPORTED_CAPABILITY", Message: "The pinned Workspace helper does not support protected file transfers.", Status: http.StatusUnprocessableEntity, NotDispatched: true}
		case diagnostic == "workspace transfer failed: GUEST_FILE_LIMIT":
			return &Error{Code: "GUEST_FILE_LIMIT", Message: "The selected Guest file exceeds 8 MiB.", Status: http.StatusUnprocessableEntity}
		case action == "directory" && diagnostic == "workspace transfer failed: invalid workspace operation":
			return &Error{Code: "UNSUPPORTED_CAPABILITY", Message: "The pinned Workspace helper does not support directory operations.", Status: http.StatusUnprocessableEntity}
		case action == "directory" && diagnostic == "workspace transfer failed: DIRECTORY_CURSOR":
			return &Error{Code: "STALE_CURSOR", Message: "The Guest directory changed. Restart listing from the first page.", Status: http.StatusConflict}
		case action == "directory" && diagnostic == "workspace transfer failed: DIRECTORY_CONFLICT":
			return &Error{Code: "SYNC_CONFLICT", Message: "The selected Guest path already exists.", Status: http.StatusConflict}
		case action == "directory" && diagnostic == "workspace transfer failed: DIRECTORY_LIMIT":
			return &Error{Code: "GUEST_FILE_LIMIT", Message: "The Guest directory exceeds the scan limit.", Status: http.StatusUnprocessableEntity}
		case action == "directory" && diagnostic == "workspace transfer failed: invalid workspace archive":
			return invalidTransfer()
		case diagnostic == "workspace transfer failed: SYNC_CONFLICT":
			return &Error{Code: "SYNC_CONFLICT", Message: "The Guest file differs from the expected digest.", Status: http.StatusConflict}
		case diagnostic == "workspace transfer failed: workspace is already populated":
			return &Error{Code: "WORKSPACE_BUSY", Message: "The Guest workspace already contains data that differs from the checkpoint.", Status: http.StatusConflict}
		case (action == "directory" || action == "read-safe") && strings.HasSuffix(diagnostic, ": no such file or directory"):
			return &Error{Code: "PROVIDER_NOT_FOUND", Message: "The Guest file was not found.", Status: http.StatusNotFound}
		default:
			return &Error{Code: "GUEST_WORKSPACE_TRANSFER_FAILED", Message: "The Guest rejected the bounded Workspace transfer.", Status: http.StatusConflict}
		}
	}
	if exit.Truncated || json.Unmarshal([]byte(exit.Stdout), receipt) != nil {
		return protocolFailure()
	}
	return nil
}

func (t e2bWorkspaceTransfer) clean(ctx context.Context) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	for _, file := range []string{t.data, t.request} {
		_, _ = t.provider.startProcess(cleanup, t.sandbox, Command{Executable: e2bWorkspaceHelper,
			Args: []string{"clean", file}, Directory: "/workspace", Timeout: time.Second})
	}
}

func invalidTransfer() *Error {
	return &Error{Code: "INVALID_ARGUMENT", Message: "A valid path and bounded Guest transfer are required.", Status: http.StatusBadRequest, NotDispatched: true}
}

func guestTransferDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (e *E2B) ImportWorkspace(ctx context.Context, ref Ref, expected guestarchive.Receipt, input io.Reader) (guestarchive.Receipt, error) {
	if !expected.Valid() || input == nil {
		return guestarchive.Receipt{}, invalidTransfer()
	}
	transfer, err := e.workspaceTransfer(ctx, ref, "checkpoint", ".tar")
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	defer transfer.clean(ctx)
	if err := e.uploadStaged(ctx, transfer.sandbox, transfer.data, expected.Size, input); err != nil {
		return guestarchive.Receipt{}, err
	}
	var receipt guestarchive.Receipt
	if err := transfer.run(ctx, "import", expected, &receipt); err != nil {
		return guestarchive.Receipt{}, err
	}
	if receipt != expected {
		return guestarchive.Receipt{}, protocolFailure()
	}
	return receipt, nil
}

func (e *E2B) ExportWorkspace(ctx context.Context, ref Ref, binding guestarchive.Binding, paths []string, output io.Writer) (guestarchive.Receipt, error) {
	return e.exportWorkspace(ctx, ref, binding, map[string]any{"binding": binding, "paths": paths}, output)
}

func (e *E2B) ExportWorkspaceCheckpoint(ctx context.Context, ref Ref, binding guestarchive.Binding, selection guestarchive.CheckpointSelection, output io.Writer) (guestarchive.Receipt, error) {
	return e.exportWorkspace(ctx, ref, binding, map[string]any{"binding": binding, "checkpoint": selection}, output)
}

func (e *E2B) exportWorkspace(ctx context.Context, ref Ref, binding guestarchive.Binding, request any, output io.Writer) (guestarchive.Receipt, error) {
	if !binding.Valid() || output == nil {
		return guestarchive.Receipt{}, invalidTransfer()
	}
	transfer, err := e.workspaceTransfer(ctx, ref, "checkpoint", ".tar")
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	defer transfer.clean(ctx)
	var receipt guestarchive.Receipt
	if err := transfer.run(ctx, "export", request, &receipt); err != nil {
		return guestarchive.Receipt{}, err
	}
	if receipt.Binding != binding || !receipt.Valid() {
		return guestarchive.Receipt{}, protocolFailure()
	}
	input, err := e.openDownload(ctx, transfer.sandbox, transfer.data)
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	defer input.Close()
	if err := guestarchive.Verify(ctx, receipt, io.TeeReader(input, output)); err != nil {
		return guestarchive.Receipt{}, protocolFailure()
	}
	if extra, err := io.Copy(io.Discard, io.LimitReader(input, 1)); err != nil || extra != 0 {
		return guestarchive.Receipt{}, protocolFailure()
	}
	return receipt, nil
}

func (e *E2B) ReadFile(ctx context.Context, ref Ref, name string, offset, limit int) (GuestFile, error) {
	if !guestarchive.ValidGuestFilePath(name) || offset < 0 || limit < 1 || limit > guestarchive.MaxArtifactFileBytes {
		return GuestFile{}, invalidTransfer()
	}
	transfer, err := e.workspaceTransfer(ctx, ref, "file", ".data")
	if err != nil {
		return GuestFile{}, err
	}
	defer transfer.clean(ctx)
	var receipt guestarchive.FileReceipt
	if err := transfer.run(ctx, "read-safe", guestarchive.FileRequest{Path: name, Offset: offset, Limit: limit}, &receipt); err != nil {
		return GuestFile{}, err
	}
	if receipt.Path == name && receipt.Size > guestarchive.MaxArtifactFileBytes {
		return GuestFile{}, &Error{Code: "GUEST_FILE_LIMIT", Message: "The selected Guest file exceeds 8 MiB.", Status: http.StatusUnprocessableEntity}
	}
	start := min(int64(offset), receipt.Size)
	end := min(start+int64(limit), receipt.Size)
	if receipt.Path != name || receipt.Size < 0 || receipt.Size > guestarchive.MaxArtifactFileBytes ||
		receipt.TransferSize != end-start || receipt.Truncated != (end < receipt.Size) ||
		!guestarchive.ValidDigest(receipt.SHA256) || !guestarchive.ValidDigest(receipt.TransferSHA256) {
		return GuestFile{}, protocolFailure()
	}
	content, err := e.download(ctx, transfer.sandbox, transfer.data, receipt.TransferSize)
	if err != nil || int64(len(content)) != receipt.TransferSize || guestTransferDigest(content) != receipt.TransferSHA256 ||
		start == 0 && end == receipt.Size && receipt.SHA256 != receipt.TransferSHA256 {
		return GuestFile{}, protocolFailure()
	}
	return GuestFile{Path: name, Content: content, SHA256: receipt.SHA256, Size: receipt.Size, Truncated: receipt.Truncated}, nil
}

func (e *E2B) WriteFile(ctx context.Context, ref Ref, name, tag string, expected *string, content []byte) (GuestFile, error) {
	if !guestarchive.ValidGuestFilePath(name) || !guestarchive.ValidDigest(tag) || len(content) > guestarchive.MaxArtifactFileBytes ||
		expected != nil && !guestarchive.ValidDigest(*expected) {
		return GuestFile{}, invalidTransfer()
	}
	transfer, err := e.workspaceTransfer(ctx, ref, "file", ".data")
	if err != nil {
		return GuestFile{}, err
	}
	defer transfer.clean(ctx)
	request := guestarchive.FileRequest{Path: name, Tag: tag, ExpectSHA256: expected, TransferSHA256: guestTransferDigest(content), Size: int64(len(content))}
	if err := e.uploadStaged(ctx, transfer.sandbox, transfer.data, request.Size, bytes.NewReader(content)); err != nil {
		return GuestFile{}, err
	}
	var receipt guestarchive.FileReceipt
	if err := transfer.run(ctx, "write-safe", request, &receipt); err != nil {
		return GuestFile{}, err
	}
	if receipt.Path != name || receipt.Size != request.Size || receipt.SHA256 != request.TransferSHA256 {
		return GuestFile{}, protocolFailure()
	}
	return GuestFile{Path: name, SHA256: receipt.SHA256, Size: receipt.Size}, nil
}
