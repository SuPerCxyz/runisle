package runtime

import (
	"context"
	"path"
	"strings"

	"runisle/internal/guestarchive"
)

type GuestDirectories interface {
	GuestDirectory(context.Context, Ref, guestarchive.DirectoryRequest) (guestarchive.DirectoryResult, error)
}

func (e *E2B) GuestDirectory(ctx context.Context, ref Ref, q guestarchive.DirectoryRequest) (guestarchive.DirectoryResult, error) {
	var result guestarchive.DirectoryResult
	if !q.Valid() || q.Action == "delete" {
		return result, invalidTransfer()
	}
	transfer, err := e.workspaceTransfer(ctx, ref, "file", ".data")
	if err != nil {
		return result, err
	}
	defer transfer.clean(ctx)
	if err := transfer.run(ctx, "directory", q, &result); err != nil {
		return result, err
	}
	return result, verifyDirectory(q, result)
}

func verifyDirectory(q guestarchive.DirectoryRequest, r guestarchive.DirectoryResult) error {
	if r.Items == nil {
		return protocolFailure()
	}
	if q.Action == "mkdir" || q.Action == "delete" {
		if len(r.Items) != 1 || r.Items[0].Path != q.Path || r.Next != nil || r.Changed ||
			(q.Action == "mkdir" && r.Items[0].Type != "directory") {
			return protocolFailure()
		}
	} else {
		if len(r.Items) > q.Limit || r.Next != nil && (len(*r.Next) > 2048 || !strings.HasPrefix(*r.Next, q.Action+"."+q.Scope+".")) {
			return protocolFailure()
		}
		if q.Action == "watch" {
			if len(r.Items) != 0 || r.Next == nil || !guestarchive.ValidDigest(strings.TrimPrefix(*r.Next, q.Action+"."+q.Scope+".")) ||
				r.Changed != (q.Cursor != "" && q.Cursor != *r.Next) {
				return protocolFailure()
			}
		} else if r.Changed || r.Next != nil && (len(r.Items) == 0 || *r.Next == q.Cursor) {
			return protocolFailure()
		}
	}
	last := ""
	for _, entry := range r.Items {
		if !guestarchive.DirectoryPath(entry.Path) || entry.Path == "." || entry.Path <= last || q.Action == "list" && path.Dir(entry.Path) != q.Path ||
			entry.Type != "file" && entry.Type != "directory" && entry.Type != "symlink" || entry.Size < 0 || entry.Size > 1<<40 ||
			len(entry.Mode) > 8 || entry.Modified != nil && (entry.Modified.Year() < 1 || entry.Modified.Year() > 9999) {
			return protocolFailure()
		}
		last = entry.Path
	}
	return nil
}
