package connector

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"runisle/internal/platform"
)

const grantFile = "runisle-connector.key"

var errDirectoryAuthorization = errors.New("the approved directory, instance or private credential file is unavailable; use the same authorized root and a separate private state directory")
var errLostReceipt = errors.New("could not durably store the new Connector approval; review Project identities and revoke the issued credential before registering again in a new state directory")

type LocalAccess struct {
	AuthorizedRoot string
	Root           string
	State          string
	Policy         Policy
}

type directoryGrant struct {
	input       LocalAccess
	directory   [32]byte
	Origin      string                    `json:"origin"`
	Binding     platform.ConnectorBinding `json:"binding"`
	Token       string                    `json:"workspace_token"`
	Seed        []byte                    `json:"seed"`
	Fingerprint string                    `json:"directory"`
}

func (d *directoryGrant) open() (*os.Root, error) {
	root, f, err := d.access(false)
	if err != nil {
		return nil, err
	}
	f.Close()
	return root, nil
}

func (d *directoryGrant) sign(action platform.ConnectorAction) (string, error) {
	root, err := d.open()
	if err != nil {
		return "", err
	}
	defer root.Close()
	if !d.Binding.Expires.After(time.Now()) {
		return "", platform.LocalSourceUnavailable()
	}
	return action.Sign(d.Binding.ID, d.Seed, d.directory[:], d.Token)
}

func (c *Client) readGrant(input LocalAccess) (*directoryGrant, error) {
	d := &directoryGrant{input: input}
	root, f, err := d.access(false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 8192))
	dec.DisallowUnknownFields()
	if dec.Decode(d) != nil || !errors.Is(dec.Decode(new(any)), io.EOF) || d.Origin != c.origin ||
		d.Fingerprint != hex.EncodeToString(d.directory[:]) || len(d.Seed) != ed25519.SeedSize || d.Token == "" ||
		!platform.ValidID(d.Binding.ID) || !platform.ValidID(d.Binding.Input) || !platform.ValidID(d.Binding.Project) || !platform.ValidID(d.Binding.Identity) {
		return nil, errDirectoryAuthorization
	}
	return d, nil
}

func (c *Client) RegisterLocal(ctx context.Context, input LocalAccess, project, source, revision string) (platform.ConnectorBinding, error) {
	var zero platform.ConnectorBinding
	if !platform.ValidID(project) || !platform.ValidID(source) || !platform.ValidID(revision) {
		return zero, errors.New("supply the authorized project, source and last published revision")
	}
	path := "/projects/" + project
	var p platform.Project
	if err := c.call(ctx, request{method: http.MethodGet, path: path, status: http.StatusOK}, &p); err != nil {
		return zero, err
	}
	if p.ID != project || p.State != "active" || p.RevisionID == nil || *p.RevisionID != revision {
		return zero, platform.StaleVersion()
	}
	d := directoryGrant{input: input, Origin: c.origin}
	root, file, err := d.access(true)
	if err != nil {
		return zero, err
	}
	defer root.Close()
	defer file.Close()
	sourceDigest, err := localInputDigest(ctx, root, input.Policy)
	if err != nil {
		return zero, err
	}
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return zero, errDirectoryAuthorization
	}
	d.Seed = private.Seed()
	d.Fingerprint = hex.EncodeToString(d.directory[:])
	key := platform.NewID("connector-register")
	enrollment := platform.ConnectorEnrollment{Input: source, Revision: revision, PublicKey: base64.RawURLEncoding.EncodeToString(pub), Directory: d.Fingerprint, Snapshot: sourceDigest}
	enrollment.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, enrollment.SigningPayload(project, p.Version, key)))
	body, err := json.Marshal(enrollment)
	if err != nil {
		return zero, err
	}
	pin, err := d.open()
	if err != nil {
		return zero, err
	}
	pin.Close()
	var response struct {
		platform.ConnectorBinding
		Token string `json:"workspace_token"`
	}
	// Only the initial response carries the opaque credential.
	err = c.call(ctx, request{method: http.MethodPost, path: path + "/connectors", key: key, match: &p.Version, status: http.StatusCreated, data: bytes.NewReader(body)}, &response)
	if err != nil {
		var problem *APIError
		if errors.As(err, &problem) && problem.Status < 500 {
			return zero, problem
		}
		return zero, errLostReceipt
	}
	if response.Project != project || response.Input != source || !platform.ValidID(response.ID) || !platform.ValidID(response.Identity) || response.Token == "" {
		return zero, errLostReceipt
	}
	d.Binding, d.Token = response.ConnectorBinding, response.Token
	if err := json.NewEncoder(file).Encode(&d); err != nil || file.Sync() != nil {
		return zero, errLostReceipt
	}
	stored, err := c.readGrant(input)
	if err != nil || stored.Token != d.Token || stored.Binding.ID != d.Binding.ID {
		return zero, errLostReceipt
	}
	return d.Binding, nil
}

func (c *Client) resolveGrant(ctx context.Context, d *directoryGrant) (platform.ProjectResolution, error) {
	var result platform.ProjectResolution
	hints := platform.ResolveHints{LocalConnectorID: d.Binding.ID}
	proof, err := d.sign(platform.ConnectorAction{Purpose: "resolve", Hints: &hints})
	if err != nil {
		return result, err
	}
	hints.LocalRepositoryToken = proof
	body, err := json.Marshal(map[string]any{"hints": hints})
	if err != nil {
		return result, err
	}
	err = c.call(ctx, request{method: http.MethodPost, path: "/projects/resolve", status: http.StatusOK, data: bytes.NewReader(body)}, &result)
	if err != nil {
		return result, err
	}
	if result.Status != "matched" || result.SelectedProject == nil || *result.SelectedProject != d.Binding.Project {
		return platform.ProjectResolution{}, platform.LocalSourceUnavailable()
	}
	return result, nil
}

func (c *Client) ResolveLocal(ctx context.Context, input LocalAccess) (platform.ProjectResolution, error) {
	d, err := c.readGrant(input)
	if err != nil {
		return platform.ProjectResolution{}, err
	}
	return c.resolveGrant(ctx, d)
}

func (c *Client) SyncLocal(ctx context.Context, input LocalAccess, base string) (SyncResult, error) {
	d, err := c.readGrant(input)
	if err != nil {
		return SyncResult{}, err
	}
	if d.Binding.Kind != "directory" {
		return SyncResult{}, errors.New("use git-archive and git-stage for a Git source")
	}
	if _, err := c.resolveGrant(ctx, d); err != nil {
		return SyncResult{}, err
	}
	input.Policy.bound = true
	return c.SyncDirectory(ctx, DirectorySync{ProjectID: d.Binding.Project, SourceID: d.Binding.Input, BaseRevisionID: base, Policy: input.Policy, binding: d})
}

func (c *Client) OpenLocal(ctx context.Context, input LocalAccess, opening platform.SessionOpen, key string) (platform.SessionOpening, error) {
	var result platform.SessionOpening
	d, err := c.readGrant(input)
	if err != nil {
		return result, err
	}
	if key == "" || opening.ExplicitProjectID != "" {
		return result, errors.New("choose an idempotency key and a fixed baseline for the registered project")
	}
	if _, err = c.resolveGrant(ctx, d); err != nil {
		return result, err
	}
	opening.Hints = platform.ResolveHints{LocalConnectorID: d.Binding.ID}
	proof, err := d.sign(platform.ConnectorAction{Purpose: "open", Opening: &opening, Key: key})
	if err != nil {
		return result, err
	}
	opening.Hints.LocalRepositoryToken = proof
	data, err := json.Marshal(opening)
	if err != nil {
		return result, err
	}
	err = c.post(ctx, request{path: "/sessions/open", status: http.StatusOK, key: key}, data, &result)
	return result, err
}
