package connector

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"runisle/internal/platform"
)

type GitUpload struct {
	ProjectID     string
	ConnectorID   string
	RepositoryRef string
	ArchiveDir    string
	BaseRevision  string
	MountPath     string
}

type PreparedGitImport struct {
	platform.StagedGitConnector
	ProjectID     string `json:"project_id"`
	ConnectorID   string `json:"local_connector_id"`
	Version       int    `json:"expected_version"`
	UploadedBytes int64  `json:"uploaded_bytes"`
}

func (c *Client) StageGitArchive(ctx context.Context, input GitUpload) (PreparedGitImport, error) {
	for _, id := range []string{input.ProjectID, input.ConnectorID, input.RepositoryRef} {
		if !platform.ValidID(id) {
			return PreparedGitImport{}, errors.New("valid project, connector and repository IDs are required")
		}
	}
	if input.MountPath == "" {
		input.MountPath = "."
	}
	projectPath := "/projects/" + url.PathEscape(input.ProjectID)
	var project platform.Project
	if err := c.call(ctx, request{method: http.MethodGet, path: projectPath, status: http.StatusOK}, &project); err != nil {
		return PreparedGitImport{}, err
	}
	if project.ID != input.ProjectID || project.State != "active" || (project.Kind != "git" && project.Kind != "mixed") {
		return PreparedGitImport{}, errors.New("an active Git or mixed project is required")
	}
	if (project.RevisionID == nil && input.BaseRevision != "") || (project.RevisionID != nil && *project.RevisionID != input.BaseRevision) {
		stale := platform.StaleVersion()
		stale.Message += " A local repository reference cannot prove a published repository, branch, HEAD or index. Preserve the archive and verify the current revision before staging."
		return PreparedGitImport{}, stale
	}
	local, err := openDirectory(input.ArchiveDir)
	if err != nil {
		return PreparedGitImport{}, err
	}
	defer local.Close()
	info, err := local.Lstat("manifest.json")
	if err != nil || info.Size() > maxSyncRequest || info.Size() < 0 {
		return PreparedGitImport{}, errors.New("the local Git archive manifest is missing or too large for synchronization")
	}
	manifest, err := openRegular(local, "manifest.json", info)
	if err != nil {
		return PreparedGitImport{}, err
	}
	defer manifest.Close()
	decoder := json.NewDecoder(io.LimitReader(manifest, maxSyncRequest+1))
	decoder.DisallowUnknownFields()
	var metadata platform.GitArchiveManifest
	if err := decoder.Decode(&metadata); err != nil {
		return PreparedGitImport{}, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return PreparedGitImport{}, errors.New("unexpected data after the local Git manifest")
	}
	if err := platform.ValidateSourceManifest(metadata.Files); err != nil {
		return PreparedGitImport{}, err
	}
	body, locations, err := prepareGitPackUpload(ctx, local, platform.GitConnectorUpload{
		ConnectorID: input.ConnectorID, Repository: input.RepositoryRef, BaseRevision: project.RevisionID,
		MountPath: input.MountPath, Archive: metadata,
	})
	if err != nil {
		return PreparedGitImport{}, err
	}
	for _, file := range metadata.Files {
		if file.LinkTarget != "" {
			continue
		}
		parts := file.Chunks
		if len(parts) == 0 {
			parts = []platform.ObjectRef{{SHA256: file.SHA256, Size: file.Size}}
		}
		for _, part := range parts {
			if _, exists := locations[part.SHA256]; exists {
				continue
			}
			name := "content/" + part.SHA256
			info, err := local.Lstat(name)
			if err != nil || info.Size() != part.Size || !info.Mode().IsRegular() {
				return PreparedGitImport{}, errors.New("local archive content is missing or corrupt")
			}
			locations[part.SHA256] = chunkLocation{ObjectRef: part, path: name, stat: info}
		}
	}
	uploaded, err := c.upload(ctx, local, project.ID, locations)
	if err != nil {
		return PreparedGitImport{}, err
	}
	result := PreparedGitImport{ProjectID: project.ID, ConnectorID: input.ConnectorID, Version: project.Version, UploadedBytes: uploaded}
	err = c.post(ctx, request{path: projectPath + "/git-connector-manifests", status: http.StatusCreated, key: platform.NewID("git-stage"),
		match: &project.Version}, body, &result.StagedGitConnector)
	return result, err
}

func (c *Client) ImportGitArchive(ctx context.Context, input PreparedGitImport) (platform.Operation, error) {
	for _, id := range []string{input.ProjectID, input.ConnectorID, input.ID} {
		if !platform.ValidID(id) {
			return platform.Operation{}, errors.New("a staged Git manifest is required")
		}
	}
	if input.Version < 1 {
		return platform.Operation{}, errors.New("a fixed project version is required")
	}
	body, err := json.Marshal(map[string]string{"source_type": "local_connector", "local_connector_id": input.ConnectorID, "manifest_id": input.ID})
	if err != nil {
		return platform.Operation{}, err
	}
	var operation platform.Operation
	err = c.post(ctx, request{path: "/projects/" + url.PathEscape(input.ProjectID) + "/import", status: http.StatusCreated,
		key: platform.NewID("git-import"), match: &input.Version}, body, &operation)
	return operation, err
}

func (c *Client) RestorePublishedGit(ctx context.Context, project, revision, repository, dest string, policy Policy) error {
	for _, id := range []string{project, revision, repository} {
		if !platform.ValidID(id) {
			return errors.New("a project, pinned revision and repository ID are required")
		}
	}
	if dest == "" {
		return errors.New("an explicit new worktree directory is required")
	}
	temp, err := os.MkdirTemp(filepath.Dir(dest), ".runisle-git-download-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	endpoint := fmt.Sprintf("%s%s/projects/%s/revisions/%s/repositories/%s/archive", c.origin, apiPath,
		url.PathEscape(project), url.PathEscape(revision), url.PathEscape(repository))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("could not download the fixed Git archive: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return &APIError{Status: res.StatusCode, Code: "GIT_DOWNLOAD_FAILED", RequestID: res.Header.Get("X-Request-ID")}
	}
	expected, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(res.Header.Get("Content-Digest"), "sha-256=:"), ":"))
	if err != nil || len(expected) != sha256.Size || res.ContentLength < 1024 || res.ContentLength > maxPackBytes+maxReconstructedBytes+(32<<20) {
		return errors.New("invalid Git archive length or digest")
	}
	if err := extractGitDownload(ctx, res.Body, res.ContentLength, expected, temp); err != nil {
		return err
	}
	return RestoreGit(ctx, temp, dest, policy)
}

func extractGitDownload(ctx context.Context, body io.Reader, length int64, expected []byte, dir string) error {
	staged, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer staged.Close()
	if err := staged.Mkdir("content", 0700); err != nil {
		return err
	}
	digest := sha256.New()
	remaining := &io.LimitedReader{R: body, N: length + 1}
	raw := io.TeeReader(remaining, digest)
	stream := tar.NewReader(raw)
	n := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		n++
		supported := (header.Name == "manifest.json" && header.Size <= maxGitOutput) ||
			(header.Name == "objects.pack" && header.Size <= maxPackBytes) ||
			(strings.HasPrefix(header.Name, "content/") && validOID(strings.TrimPrefix(header.Name, "content/"), "sha256") &&
				header.Size <= platform.MaxObjectSize)
		if !supported || n > maxFiles+2 || header.Typeflag != tar.TypeReg || header.Size < 0 {
			return errors.New("unexpected Git archive entry")
		}
		file, err := staged.OpenFile(header.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		written, err := io.Copy(file, stream)
		if closeErr := file.Close(); err != nil || closeErr != nil || written != header.Size {
			return errors.Join(errors.New("incomplete Git archive entry"), err, closeErr)
		}
	}
	if _, err := io.Copy(io.Discard, raw); err != nil || remaining.N != 1 || !bytes.Equal(expected, digest.Sum(nil)) {
		return errors.New("downloaded Git archive does not match its size and digest")
	}
	return nil
}
