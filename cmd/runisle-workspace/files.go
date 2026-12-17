package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"syscall"

	"runisle/internal/guestarchive"
)

func transferFile(ctx context.Context, root *os.Root, action, stage string, input *json.Decoder, output io.Writer) error {
	var request guestarchive.FileRequest
	if err := input.Decode(&request); err != nil || !request.Valid() || (request.Tag == "") != (action == "read" || action == "read-safe") {
		return guestarchive.ErrInvalid
	}
	if err := input.Decode(new(any)); !errors.Is(err, io.EOF) {
		return guestarchive.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	result := guestarchive.FileReceipt{Path: request.Path}
	if request.Tag == "" {
		content, err := guestarchive.ReadGuestFile(root, request.Path)
		if err != nil {
			return err
		}
		result.SHA256, result.Size = guestarchive.FileDigest(content), int64(len(content))
		start := min(request.Offset, len(content))
		end := min(start+request.Limit, len(content))
		part := content[start:end]
		result.TransferSHA256, result.TransferSize, result.Truncated = guestarchive.FileDigest(part), int64(len(part)), end < len(content)
		file, err := os.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return err
		}
		_, err = file.Write(part)
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
	} else {
		input, err := readStageFile(stage, request.Size)
		if err != nil {
			return err
		}
		content, err := io.ReadAll(io.LimitReader(input, request.Size+1))
		if err := errors.Join(err, input.Close()); err != nil {
			return err
		}
		if int64(len(content)) != request.Size || guestarchive.FileDigest(content) != request.TransferSHA256 {
			return guestarchive.ErrInvalid
		}
		if err := writeWorkspaceFile(root, request, content); err != nil {
			return err
		}
		result.SHA256, result.Size = request.TransferSHA256, request.Size
	}
	return json.NewEncoder(output).Encode(result)
}

func writeWorkspaceFile(root *os.Root, request guestarchive.FileRequest, content []byte) error {
	journal, err := os.OpenRoot("/tmp")
	key := "runisle-file-intent-" + request.Tag
	if err != nil {
		return err
	}
	defer journal.Close()
	encoded, err := json.Marshal(request)
	if err != nil {
		return err
	}
	intent, err := guestarchive.ReadGuestFile(journal, key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	replay := err == nil
	if replay && string(intent) != guestarchive.FileDigest(encoded) {
		return guestarchive.ErrFileConflict
	}
	prior, err := guestarchive.ReadGuestFile(root, request.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if replay && err == nil && guestarchive.FileDigest(prior) == request.TransferSHA256 {
		return nil
	}
	if request.ExpectSHA256 == nil && err == nil || request.ExpectSHA256 != nil && (err != nil || guestarchive.FileDigest(prior) != *request.ExpectSHA256) {
		return guestarchive.ErrFileConflict
	}
	if !replay {
		if err := guestarchive.ReplaceGuestFile(journal, key, []byte(guestarchive.FileDigest(encoded)), nil, -1); err != nil {
			return err
		}
	}
	return guestarchive.ReplaceGuestFile(root, request.Path, content, request.ExpectSHA256, -1)
}
