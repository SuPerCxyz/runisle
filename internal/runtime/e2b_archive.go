package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"

	"runisle/internal/guestarchive"
)

// UploadWorkspaceArchive stages a checkpoint in an owned Guest over envd. Validation and publication happen in the Guest.
func (e *E2B) UploadWorkspaceArchive(ctx context.Context, ref Ref, archive guestarchive.Receipt, input io.Reader) (string, error) {
	if !archive.Valid() || input == nil {
		return "", &Error{Code: "INVALID_ARGUMENT", Message: "A bounded Workspace archive is required.", Status: http.StatusBadRequest, NotDispatched: true}
	}
	sandbox, err := e.owned(ctx, ref)
	if err != nil {
		return "", err
	}
	name := "/tmp/runisle-checkpoint-" + rand.Text() + ".tar"
	dispatched := e.uploadStaged(ctx, sandbox, name, archive.Size, input)
	if dispatched != nil {
		return "", dispatched
	}
	return name, nil
}

func (e *E2B) uploadStaged(ctx context.Context, sandbox e2bInstance, name string, size int64, input io.Reader) error {
	var frame bytes.Buffer
	form := multipart.NewWriter(&frame)
	if _, err := form.CreateFormFile("file", path.Base(name)); err != nil {
		return protocolFailure()
	}
	prefix := frame.Len()
	if err := form.Close(); err != nil {
		return protocolFailure()
	}
	body := io.MultiReader(bytes.NewReader(frame.Bytes()[:prefix]), io.LimitReader(input, size), bytes.NewReader(frame.Bytes()[prefix:]))
	query := url.Values{"path": {name}, "username": {e.user}}
	req, err := e.guestRequest(ctx, sandbox, http.MethodPost, "/files", query, body)
	if err != nil {
		return err
	}
	req.ContentLength = size + int64(frame.Len())
	req.Header.Set("Content-Type", form.FormDataContentType())
	resp, err := e.http.Do(req)
	if err != nil {
		return transportFailure()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return responseFailure(resp)
	}
	var files []struct {
		Path string `json:"path"`
		Type string `json:"type"`
	}
	if err := decodeBody(resp.Body, &files); err != nil || len(files) != 1 || files[0].Path != name || files[0].Type != "file" {
		return protocolFailure()
	}
	return nil
}
