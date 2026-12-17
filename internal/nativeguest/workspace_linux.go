package nativeguest

import (
	"context"
	"errors"
	"io"
	"os"

	"runisle/internal/guestarchive"
)

func (a *agent) archive(ctx context.Context, req Request, input io.Reader, output io.Writer) Response {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running || a.poisoned || a.snapshotToken != "" || a.shuttingDown {
		return Response{Error: "GUEST_BUSY"}
	}
	if _, err := os.Stat(groupPath); !errors.Is(err, os.ErrNotExist) {
		return Response{Error: "GUEST_CLEANUP_UNVERIFIED"}
	}
	if req.Action == "workspace_import" {
		if req.Import == nil || !req.Import.Valid() {
			return Response{Error: "INVALID_ARGUMENT"}
		}
		if a.workspaceBinding != nil && *req.Import == *a.workspaceBinding {
			if err := guestarchive.Verify(ctx, *req.Import, input); err != nil {
				return Response{Error: "GUEST_ARCHIVE_IMPORT_FAILED"}
			}
			return Response{Archive: a.workspaceBinding}
		}
		if a.workspaceUsed || a.workspaceBinding != nil {
			return Response{Error: "GUEST_BUSY"}
		}
		if err := guestarchive.Import(ctx, a.root, *req.Import, input, credential, credential); err != nil {
			a.poisoned = true
			return Response{Error: "GUEST_ARCHIVE_IMPORT_FAILED"}
		}
		a.workspaceBinding = req.Import
		return Response{Archive: req.Import}
	}
	if req.Export == nil || !req.Export.Binding.Valid() {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	if a.workspaceBinding == nil || !a.workspaceBinding.Binding.Matches(req.Export.Binding) {
		return Response{Error: "SYNC_CONFLICT"}
	}
	var receipt guestarchive.Receipt
	var err error
	if req.Export.Checkpoint != nil {
		if len(req.Export.Paths) != 0 {
			return Response{Error: "INVALID_ARGUMENT"}
		}
		captures, captureErr := a.collectCheckpointGit(ctx, req.Export.Checkpoint.GitMounts)
		if captureErr != nil {
			return Response{Error: "GUEST_ARCHIVE_EXPORT_FAILED"}
		}
		defer closeGitCaptures(captures)
		receipt, err = guestarchive.ExportCheckpointWithGit(ctx, a.root, req.Export.Binding, *req.Export.Checkpoint, captures, output)
	} else {
		receipt, err = guestarchive.Export(ctx, a.root, req.Export.Binding, req.Export.Paths, output)
	}
	if err != nil {
		return Response{Error: "GUEST_ARCHIVE_EXPORT_FAILED"}
	}
	return Response{Archive: &receipt}
}
