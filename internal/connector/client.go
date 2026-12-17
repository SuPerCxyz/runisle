package connector

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"runisle/internal/platform"
)

const apiPath = "/api/v1"
const maxSyncRequest = 1 << 20

var errSyncRequest = errors.New("the atomic file manifest exceeds RunIsle's 1 MiB request limit")

// SafeSyncError keeps local paths, secrets and remote response bodies out
// of the CLI while preserving actionable failures.
func SafeSyncError(err error) error {
	var api *APIError
	if errors.As(err, &api) {
		return api
	}
	var problem *platform.Error
	if errors.As(err, &problem) && (problem.Code == "WORKSPACE_PATH_VIOLATION" || problem.Code == "STALE_VERSION" || problem.Code == "LOCAL_SOURCE_UNAVAILABLE") {
		return problem
	}
	for _, safe := range []error{errFileLimit, errFileSize, errSyncRequest, errLocalChanged} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	return errors.New("local synchronization failed; check authorization, the published revision and the local preview")
}

type Client struct {
	origin string
	token  string
	http   *http.Client
}

type APIError struct {
	Status    int
	Code      string
	RequestID string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("RunIsle returned HTTP %d (%s, request %s)", e.Status, e.Code, e.RequestID)
}

func NewClient(origin, token string) (*Client, error) {
	endpoint, err := url.Parse(origin)
	if err != nil || endpoint.Hostname() == "" || (endpoint.Path != "" && endpoint.Path != "/") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.ForceQuery {
		return nil, errors.New("--api-url must be a RunIsle origin without credentials, path, query, or fragment")
	}
	local := strings.EqualFold(endpoint.Hostname(), "localhost") || net.ParseIP(endpoint.Hostname()).IsLoopback()
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && local) {
		return nil, errors.New("--api-url requires HTTPS or a loopback HTTP origin")
	}
	if token == "" || strings.ContainsAny(token, "\r\n\t ") {
		return nil, errors.New("a valid RUNISLE_CONNECTOR_API_KEY is required")
	}
	return &Client{origin: strings.TrimRight(endpoint.String(), "/"), token: token, http: &http.Client{
		Timeout: 40 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

type DirectorySync struct {
	Root           string
	ProjectID      string
	SourceID       string
	BaseRevisionID string
	Name           string
	MountPath      string
	Policy         Policy
	binding        *directoryGrant
}

type SyncResult struct {
	platform.PublishedSource
	LocalDigest   string      `json:"local_manifest_sha256"`
	Excluded      []Exclusion `json:"excluded"`
	Retained      []Exclusion `json:"retained_from_base"`
	UploadedBytes int64       `json:"uploaded_bytes"`
	ChangedFiles  int         `json:"changed_files"`
	Unchanged     bool        `json:"unchanged"`
}

type request struct {
	method string
	path   string
	status int
	data   io.Reader
	key    string
	match  *int
}

func (c *Client) call(ctx context.Context, spec request, result any) error {
	req, err := http.NewRequestWithContext(ctx, spec.method, c.origin+apiPath+spec.path, spec.data)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if spec.key != "" {
		req.Header.Set("Idempotency-Key", spec.key)
	}
	if spec.match != nil {
		req.Header.Set("If-Match", strconv.Quote(strconv.Itoa(*spec.match)))
	}
	if spec.data != nil {
		contentType := "application/json"
		if spec.method == http.MethodPut {
			contentType = "application/octet-stream"
		}
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("RunIsle request failed: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != spec.status {
		var problem struct {
			Code      string `json:"code"`
			RequestID string `json:"request_id"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&problem)
		if !platform.ValidID(problem.Code) {
			problem.Code = "UNEXPECTED_RESPONSE"
		}
		if !platform.ValidID(problem.RequestID) {
			problem.RequestID = "-"
		}
		return &APIError{Status: res.StatusCode, Code: problem.Code, RequestID: problem.RequestID}
	}
	if result == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(result)
}

func (c *Client) SyncDirectory(ctx context.Context, input DirectorySync) (SyncResult, error) {
	if !platform.ValidID(input.ProjectID) || (input.SourceID != "" && !platform.ValidID(input.SourceID)) ||
		(input.BaseRevisionID != "" && !platform.ValidID(input.BaseRevisionID)) ||
		(input.MountPath != "" && input.MountPath != "." && !validPath(input.MountPath)) {
		return SyncResult{}, errors.New("a valid project, source, base revision and relative mount path are required")
	}
	if input.SourceID != "" && input.BaseRevisionID == "" {
		return SyncResult{}, errors.New("an existing --source requires the last synchronized --base revision")
	}
	root, err := input.open()
	if err != nil {
		return SyncResult{}, err
	}
	defer root.Close()
	hasGit, err := gitDirectory(root)
	if err != nil {
		return SyncResult{}, err
	}
	if hasGit {
		return SyncResult{}, errors.New("Git directory synchronization requires a repository import path; use inspect to collect local Git evidence")
	}
	projectPath := "/projects/" + url.PathEscape(input.ProjectID)
	var project platform.Project
	if err := c.call(ctx, request{method: http.MethodGet, path: projectPath, status: http.StatusOK}, &project); err != nil {
		return SyncResult{}, err
	}
	if project.ID != input.ProjectID || project.State != "active" || project.Kind == "git" || project.Kind == "target_only" {
		return SyncResult{}, errors.New("the project must be active and accept a directory source")
	}

	if input.BaseRevisionID != "" && (project.RevisionID == nil || input.BaseRevisionID != *project.RevisionID) {
		return SyncResult{}, c.staleDirectory(ctx, input, root, project)
	}
	plan, base, err := c.directorySource(ctx, input, project, projectPath)
	if err != nil {
		return SyncResult{}, err
	}
	before, err := scan(ctx, root, input.Policy, nil)
	if err != nil {
		return SyncResult{}, err
	}
	delta, retained := changes(base, before.Files, input.Policy)
	plan.Changes = delta
	key := platform.NewID("connector-sync")
	if input.binding != nil {
		plan.ConnectorID = input.binding.Binding.ID
		// Account for the wire length of the timestamp and Ed25519 signature
		// before uploading. Sign only after the final local checks.
		plan.ConnectorProof = strings.Repeat("a", base64.RawURLEncoding.EncodedLen(8+ed25519.SignatureSize))
	}
	body, err := json.Marshal(plan)
	plan.ConnectorProof = ""
	if err != nil {
		return SyncResult{}, err
	}
	if len(body) > maxSyncRequest {
		return SyncResult{}, errSyncRequest
	}
	if input.binding != nil {
		if _, err := c.resolveGrant(ctx, input.binding); err != nil {
			return SyncResult{}, err
		}
		for k, location := range before.chunks {
			location.grant = input.binding
			before.chunks[k] = location
		}
	}
	uploaded, err := c.upload(ctx, root, project.ID, before.chunks)
	if err != nil {
		return SyncResult{}, err
	}
	after, err := scan(ctx, root, input.Policy, nil)
	if err != nil {
		return SyncResult{}, err
	}
	if !sameSnapshot(before, after) {
		return SyncResult{}, errLocalChanged
	}
	if input.binding == nil && !input.sameRoot(root) {
		return SyncResult{}, errLocalChanged
	}
	result := SyncResult{LocalDigest: after.Digest, Excluded: after.Excluded, Retained: retained,
		UploadedBytes: uploaded, ChangedFiles: len(plan.Changes)}
	if input.binding != nil {
		plan.ConnectorProof, err = input.binding.sign(platform.ConnectorAction{Purpose: "sync", Project: project.ID, Version: project.Version, Key: key, Sync: &plan})
		if err != nil {
			return SyncResult{}, err
		}
		body, err = json.Marshal(plan)
		if err != nil || len(body) > maxSyncRequest {
			return SyncResult{}, errors.New("the signed manifest exceeds RunIsle's request limit")
		}
	}
	if err := c.post(ctx, request{path: projectPath + "/sync", status: http.StatusCreated,
		key: key, match: &project.Version}, body, &result.PublishedSource); err != nil {
		return SyncResult{}, err
	}
	result.Unchanged = result.ProjectVersion == project.Version
	return result, nil
}

func (c *Client) directorySource(ctx context.Context, input DirectorySync, project platform.Project, projectPath string) (platform.SyncSource, []platform.File, error) {
	plan := platform.SyncSource{SourceID: input.SourceID, SourceType: "directory", Name: input.Name,
		MountPath: input.MountPath, BaseRevisionID: project.RevisionID}
	if input.SourceID == "" {
		if plan.MountPath == "" {
			plan.MountPath = "."
		}
		if plan.Name == "" {
			plan.Name = "Local directory"
		}
		if project.RevisionID != nil {
			var revision platform.ProjectRevision
			if err := c.call(ctx, request{method: http.MethodGet, path: projectPath + "/revisions/" + url.PathEscape(*project.RevisionID),
				status: http.StatusOK}, &revision); err != nil {
				return plan, nil, err
			}
			for _, item := range revision.Items {
				if plan.MountPath == item.MountPath || plan.MountPath == "." || item.MountPath == "." ||
					strings.HasPrefix(item.MountPath, plan.MountPath+"/") || strings.HasPrefix(plan.MountPath, item.MountPath+"/") {
					return plan, nil, fmt.Errorf("mount overlaps source %s at %q; specify --source to update an existing directory", item.InputID(), item.MountPath)
				}
			}
		}
		return plan, nil, nil
	}
	if project.RevisionID == nil {
		return plan, nil, errors.New("the project has no published source revision")
	}
	var manifest platform.SourceManifest
	if err := c.call(ctx, request{method: http.MethodGet,
		path: projectPath + "/revisions/" + url.PathEscape(*project.RevisionID) + "/sources/" + url.PathEscape(input.SourceID), status: http.StatusOK},
		&manifest); err != nil {
		return plan, nil, err
	}
	if manifest.SourceType != "directory" {
		return plan, nil, errors.New("the selected source is not a directory")
	}
	plan.Name = ""
	if plan.MountPath == "" {
		plan.MountPath = manifest.MountPath
	}
	return plan, manifest.Files, nil
}

func changes(base, current []platform.File, policy Policy) ([]platform.FileChange, []Exclusion) {
	previous := make(map[string]platform.File, len(base))
	for _, file := range base {
		previous[file.Path] = file
	}
	result := []platform.FileChange{}
	for _, file := range current {
		if original, exists := previous[file.Path]; !exists || !reflect.DeepEqual(original, file) {
			result = append(result, platform.FileChange{Path: file.Path, File: &file})
		}
		delete(previous, file.Path)
	}
	retained := []Exclusion{}
	for name := range previous {
		reason := policy.ignored(name)
		if reason == "" {
			result = append(result, platform.FileChange{Path: name, Delete: true})
		} else {
			retained = append(retained, Exclusion{Path: name, Reason: reason})
		}
	}
	slices.SortFunc(result, func(a, b platform.FileChange) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(retained, func(a, b Exclusion) int { return strings.Compare(a.Path, b.Path) })
	return result, retained
}

func (c *Client) upload(ctx context.Context, root *os.Root, project string, locations map[string]chunkLocation) (int64, error) {
	digests := make([]string, 0, len(locations))
	for digest := range locations {
		digests = append(digests, digest)
	}
	slices.Sort(digests)
	var sent int64
	for batch := range slices.Chunk(digests, maxChunks) {
		refs := make([]platform.ObjectRef, 0, len(batch))
		for _, digest := range batch {
			refs = append(refs, locations[digest].ObjectRef)
		}
		body, err := json.Marshal(struct {
			Project string               `json:"project_id"`
			Chunks  []platform.ObjectRef `json:"chunks"`
		}{Project: project, Chunks: refs})
		if err != nil {
			return sent, err
		}
		var upload platform.Upload
		if err := c.post(ctx, request{path: "/uploads", status: http.StatusCreated,
			key: platform.NewID("connector-upload")}, body, &upload); err != nil {
			return sent, err
		}
		added, err := c.finishUpload(ctx, root, project, upload, refs, locations)
		sent += added
		if err != nil {
			return sent, err
		}
	}
	return sent, nil
}

func (c *Client) finishUpload(ctx context.Context, root *os.Root, project string, upload platform.Upload,
	refs []platform.ObjectRef, locations map[string]chunkLocation) (int64, error) {
	if !platform.ValidID(upload.ID) {
		return 0, errors.New("upload session returned an invalid ID")
	}
	path := "/uploads/" + url.PathEscape(upload.ID)
	var sent int64
	for retrying := false; ; retrying = true {
		refreshed := false
		if err := validateUpload(upload, project, refs); err != nil {
			return sent, err
		}
		for _, part := range upload.MissingChunks {
			location := locations[part.SHA256]
			if location.grant != nil {
				if _, err := c.resolveGrant(ctx, location.grant); err != nil {
					return sent, err
				}
			}
			body, err := chunkReader(root, location)
			if err != nil {
				return sent, err
			}
			err = c.call(ctx, request{method: http.MethodPut, path: path + "/chunks/" + strconv.Itoa(part.Index),
				status: http.StatusNoContent, data: body}, nil)
			if err == nil {
				sent += part.Size
				continue
			}
			if retrying || !canRetry(ctx, err) {
				return sent, err
			}
			var remaining platform.Upload
			if err := c.call(ctx, request{method: http.MethodGet, path: path, status: http.StatusOK}, &remaining); err != nil {
				return sent, err
			}
			if remaining.ID != upload.ID {
				return sent, errors.New("upload resume returned a different session")
			}
			if err := validateUpload(remaining, project, refs); err != nil {
				return sent, err
			}
			if !slices.Contains(remaining.MissingChunks, part) {
				sent += part.Size
			}
			upload, refreshed = remaining, true
			break
		}
		if !refreshed {
			return sent, nil
		}
	}
}

func validateUpload(upload platform.Upload, project string, refs []platform.ObjectRef) error {
	if upload.ProjectID != project {
		return errors.New("upload session does not match the requested project")
	}
	missing := make(map[int]bool, len(upload.MissingChunks))
	var required int64
	for _, part := range upload.MissingChunks {
		if part.Index < 0 || part.Index >= len(refs) || refs[part.Index] != part.ObjectRef || missing[part.Index] {
			return errors.New("upload session returned an unexpected chunk")
		}
		missing[part.Index] = true
		required += part.Size
	}
	if upload.RequiredUploadBytes != required {
		return errors.New("upload session returned an inconsistent byte count")
	}
	return nil
}

func (c *Client) post(ctx context.Context, spec request, raw []byte, result any) error {
	spec.method, spec.data = http.MethodPost, bytes.NewReader(raw)
	err := c.call(ctx, spec, result)
	if !canRetry(ctx, err) {
		return err
	}
	spec.data = bytes.NewReader(raw)
	return c.call(ctx, spec, result)
}

func canRetry(ctx context.Context, err error) bool {
	if ctx.Err() != nil || err == nil {
		return false
	}
	var api *APIError
	var transport *url.Error
	return (errors.As(err, &api) && api.Status >= 500) || errors.As(err, &transport) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}
