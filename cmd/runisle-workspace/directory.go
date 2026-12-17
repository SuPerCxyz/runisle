package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"runisle/internal/guestarchive"
)

func directory(ctx context.Context, root *os.Root, input *json.Decoder, output io.Writer) error {
	var q guestarchive.DirectoryRequest
	if err := input.Decode(&q); err != nil || !q.Valid() || q.Action == "delete" {
		return guestarchive.ErrInvalid
	}
	if err := input.Decode(new(any)); !errors.Is(err, io.EOF) {
		return guestarchive.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var result guestarchive.DirectoryResult
	var err error
	if q.Action == "mkdir" {
		var entry guestarchive.DirectoryEntry
		entry, err = makeDirectoryOnce(root, q)
		result.Items = []guestarchive.DirectoryEntry{entry}
	} else {
		result, err = guestarchive.ReadDirectory(ctx, root, q)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(result)
}

func makeDirectoryOnce(root *os.Root, q guestarchive.DirectoryRequest) (guestarchive.DirectoryEntry, error) {
	journal, err := os.OpenRoot("/tmp")
	if err != nil {
		return guestarchive.DirectoryEntry{}, err
	}
	defer journal.Close()
	raw, err := json.Marshal(q)
	if err != nil {
		return guestarchive.DirectoryEntry{}, err
	}
	key := "runisle-mkdir-intent-" + q.Tag
	if saved, err := guestarchive.ReadGuestFile(journal, key); err == nil {
		if string(saved) != guestarchive.FileDigest(raw) {
			return guestarchive.DirectoryEntry{}, guestarchive.ErrFileConflict
		}
		return guestarchive.InspectDirectory(root, q.Path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return guestarchive.DirectoryEntry{}, err
	}
	entry, err := guestarchive.MakeDirectory(root, q, -1, -1)
	if err != nil {
		return guestarchive.DirectoryEntry{}, err
	}
	if err := guestarchive.ReplaceGuestFile(journal, key, []byte(guestarchive.FileDigest(raw)), nil, -1); err != nil {
		return guestarchive.DirectoryEntry{}, err
	}
	return entry, nil
}
