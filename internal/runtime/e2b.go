package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"runisle/internal/guestarchive"
)

const (
	envdPort       = "49983"
	ownerMetadata  = "runisle-creation"
	maxAPIResponse = 2 << 20
)

var (
	providerID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,127}$`)
	envdUser   = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	buildRef   = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9_-]*/)?[a-z0-9][a-z0-9_-]*:[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)
	teamID     = regexp.MustCompile(`^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)
)

type E2BConfig struct {
	APIOrigin             string
	ProxyOrigin           string
	APIKey                string
	GuestUser             string
	TeamID                string
	WorkspaceHelperSHA256 string
}

type E2B struct {
	terminals envdStreams

	api         *url.URL
	proxy       *url.URL
	key         string
	user        string
	team        string
	helperHash  string
	http        *http.Client
	fingerprint string
}

func NewE2B(config E2BConfig) (*E2B, error) {
	api, apiErr := origin(config.APIOrigin)
	proxy, proxyErr := origin(config.ProxyOrigin)
	if apiErr != nil || proxyErr != nil || strings.TrimSpace(config.APIKey) == "" ||
		strings.ContainsAny(config.APIKey, "\r\n") || !envdUser.MatchString(config.GuestUser) || config.GuestUser == "root" || !teamID.MatchString(config.TeamID) {
		return nil, fmt.Errorf("E2B requires API and proxy origins, a team UUID, a server credential and a non-root guest username")
	}
	if config.WorkspaceHelperSHA256 != "" && !guestarchive.ValidDigest(config.WorkspaceHelperSHA256) {
		return nil, fmt.Errorf("E2B requires a SHA-256 digest for the optional workspace helper")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ResponseHeaderTimeout = 12 * time.Second
	return &E2B{
		api: api, proxy: proxy, key: config.APIKey, user: config.GuestUser, team: config.TeamID,
		helperHash:  config.WorkspaceHelperSHA256,
		http:        &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		fingerprint: fmt.Sprintf("team:%x", sha256.Sum256([]byte(api.String()+"\n"+proxy.String()+"\n"+config.GuestUser+"\n"+config.TeamID))),
	}, nil
}

func origin(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || u == nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil ||
		u.Opaque != "" || u.Fragment != "" || u.ForceQuery || u.RawQuery != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("invalid provider origin")
	}
	u.Path = ""
	return u, nil
}

func (e *E2B) MatchesWorkspaceImage(sha string) bool {
	return e.user == "runisle" && e.helperHash != "" && e.helperHash == sha
}

func (e *E2B) Kind() string        { return E2BKind }
func (e *E2B) Fingerprint() string { return e.fingerprint }

func (e *E2B) LegacyFingerprint() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(e.api.String()+"\n"+e.proxy.String()+"\n"+e.user+"\n"+e.key)))
}

func (e *E2B) VerifyScope(ctx context.Context) error {
	now := time.Now()
	query := url.Values{"start": {strconv.FormatInt(now.Add(-time.Minute).Unix(), 10)}, "end": {strconv.FormatInt(now.Unix(), 10)}}
	var metrics []json.RawMessage
	if err := e.apiRequest(ctx, http.MethodGet, "/teams/"+e.team+"/metrics", query, "", nil, &metrics, 200); err != nil {
		return err
	}
	if metrics == nil {
		return protocolFailure()
	}
	return nil
}

func ValidBuildRef(value string) bool { return len(value) <= 256 && buildRef.MatchString(value) }

type e2bInstance struct {
	AllowInternet *bool       `json:"allowInternetAccess"`
	Network       *e2bNetwork `json:"network"`
	ID            string      `json:"sandboxID"`
	EnvdVersion   string      `json:"envdVersion"`
	State         string      `json:"state"`
	EnvdToken     string      `json:"envdAccessToken"`

	Metadata                map[string]string `json:"metadata"`
	CPUCount                int               `json:"cpuCount"`
	MemoryMB                int               `json:"memoryMB"`
	EndAt                   time.Time         `json:"endAt"`
	ExpiresAt               *time.Time        `json:"expiresAt"`
	PausedRetention         *int64            `json:"pausedRetentionSeconds"`
	PauseMode               string            `json:"pauseMode"`
	EnvdUnresponsiveAtPause bool              `json:"envdUnresponsiveAtPause"`
}

func (s e2bInstance) view() Instance {
	instance := Instance{ID: s.ID, State: s.State, EnvdVersion: s.EnvdVersion, CPUCount: s.CPUCount,
		MemoryMB: s.MemoryMB, EndAt: s.EndAt, Retention: s.PausedRetention}
	if s.State == "paused" {
		// E2B's paused endAt is capture time and an omitted pauseMode can mean capture is still in progress.
		instance.EndAt = time.Time{}
		instance.PausedUntil, instance.PauseMode = s.ExpiresAt, s.PauseMode
		instance.MemoryReady = s.PauseMode == "full" && !s.EnvdUnresponsiveAtPause
	}
	return instance
}

func request(ctx context.Context, target *url.URL, method, path string, query url.Values, body io.Reader) (*http.Request, error) {
	u := *target
	u.Path, u.RawQuery = path, query.Encode()
	r, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err == nil && method != http.MethodGet {
		// Dispatch and replay are governed by the persisted operation.
		r.GetBody = nil
	}
	return r, err
}

func (e *E2B) apiRequest(ctx context.Context, method, path string, query url.Values, key string, input, output any, expected ...int) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	r, err := request(ctx, e.api, method, path, query, body)
	if err != nil {
		return err
	}
	r.Header.Set("X-API-Key", e.key)
	if input != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	var gotConnection atomic.Bool
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { gotConnection.Store(true) },
	}))
	resp, err := e.http.Do(r)
	if err != nil {
		failure := transportFailure()
		failure.NotDispatched = !gotConnection.Load()
		return failure
	}
	defer resp.Body.Close()
	if !accepted(resp.StatusCode, expected) {
		return responseFailure(resp)
	}
	if output == nil {
		return nil
	}
	if err := decodeBody(resp.Body, output); err != nil {
		return protocolFailure()
	}
	return nil
}

func accepted(status int, wanted []int) bool {
	for _, code := range wanted {
		if status == code {
			return true
		}
	}
	return false
}

func decodeBody(in io.Reader, result any) error {
	body, err := io.ReadAll(io.LimitReader(in, maxAPIResponse+1))
	if err != nil || len(body) > maxAPIResponse {
		return protocolFailure()
	}
	return json.Unmarshal(body, result)
}

func transportFailure() *Error {
	return &Error{Code: "PROVIDER_UNAVAILABLE", Message: "The runtime response could not be confirmed.", Status: http.StatusBadGateway, Uncertain: true}
}

func protocolFailure() *Error {
	return &Error{Code: "PROVIDER_PROTOCOL", Message: "The runtime returned an invalid response.", Status: http.StatusBadGateway, Uncertain: true}
}

func responseFailure(resp *http.Response) *Error {
	var body struct {
		Code string `json:"error_code"`
	}
	parseErr := decodeBody(resp.Body, &body)
	switch {
	case body.Code == "idempotency_in_progress" || body.Code == "idempotency_outcome_unknown":
		return &Error{Code: "PROVIDER_OUTCOME_UNKNOWN", Message: "The runtime has not confirmed the previous request.", Status: 503, Uncertain: true}
	case body.Code == "idempotency_request_mismatch":
		return &Error{Code: "PROVIDER_CONFLICT", Message: "The runtime operation key conflicts with an earlier request.", Status: 409}
	case parseErr == nil && resp.Request != nil && resp.Request.Method == http.MethodPost && resp.Request.URL.Path == "/v2/sandboxes" &&
		strings.EqualFold(resp.Header.Get("Should-Retry"), "true"):
		return &Error{Code: "PROVIDER_CREATE_RETRY", Message: "The runtime refused the creation before allocating a sandbox.", Status: 503, NotDispatched: true}
	case resp.StatusCode == 404:
		return &Error{Code: "PROVIDER_NOT_FOUND", Message: "The runtime resource was not found.", Status: 404}
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return &Error{Code: "PROVIDER_ACCESS_DENIED", Message: "The runtime denied service authorization.", Status: 502}
	case resp.StatusCode == 429:
		return &Error{Code: "PROVIDER_CAPACITY", Message: "The runtime is at capacity.", Status: 503}
	case resp.StatusCode == 409:
		return &Error{Code: "PROVIDER_CONFLICT", Message: "The runtime rejected the requested state change.", Status: 409}
	case resp.StatusCode == 400 || resp.StatusCode == 422:
		return &Error{Code: "PROVIDER_REJECTED", Message: "The runtime rejected the requested parameters.", Status: 422}
	default:
		return transportFailure()
	}
}

func ttlSeconds(timeout time.Duration) (int, error) {
	seconds := int(timeout / time.Second)
	if seconds < 1 || seconds > 2147483647 {
		return 0, &Error{Code: "EXPIRED", Message: "The runtime time budget is unavailable.", Status: 409}
	}
	return seconds, nil
}

func (e *E2B) Create(ctx context.Context, input CreateRequest) (Instance, error) {
	seconds, err := ttlSeconds(input.Timeout)
	if err != nil {
		return Instance{}, err
	}
	if !ValidBuildRef(input.BuildRef) || !providerID.MatchString(input.CreationKey) {
		return Instance{}, &Error{Code: "INVALID_BUILD", Message: "An immutable E2B build and ownership marker are required.", Status: 422}
	}
	payload := map[string]any{
		"templateID": input.BuildRef, "timeout": seconds,
		"metadata":  map[string]string{ownerMetadata: input.CreationKey},
		"autoPause": false, "autoResume": map[string]bool{"enabled": false},
		"allow_internet_access": false, "network": map[string]bool{"allowPublicTraffic": false},
	}
	if input.CPUCount > 0 {
		payload["cpuCount"] = input.CPUCount
	}
	if input.MemoryMB > 0 {
		payload["memoryMB"] = input.MemoryMB
	}
	var created e2bInstance
	if err := e.apiRequest(ctx, http.MethodPost, "/v2/sandboxes", nil, input.CreationKey, payload, &created, 201); err != nil {
		return Instance{}, err
	}
	if !providerID.MatchString(created.ID) {
		return Instance{}, protocolFailure()
	}

	return created.view(), nil
}

func (e *E2B) FindCreation(ctx context.Context, key string) (Instance, error) {
	found, err := e.findCreationRecords(ctx, key)
	if err != nil {
		return Instance{}, err
	}
	if len(found) == 0 {
		return Instance{}, &Error{Code: "PROVIDER_NOT_FOUND", Message: "No matching runtime resource is currently visible.", Status: 404}
	}
	return e.Get(ctx, Ref{ID: found[0].ID, CreationKey: key})
}

func (e *E2B) findCreationRecords(ctx context.Context, key string) ([]e2bInstance, error) {
	if !providerID.MatchString(key) {
		return nil, protocolFailure()
	}
	filter := url.Values{ownerMetadata: {key}}.Encode()
	query := url.Values{"metadata": {filter}, "limit": {"2"}}
	var found []e2bInstance
	if err := e.apiRequest(ctx, http.MethodGet, "/v2/sandboxes", query, "", nil, &found, 200); err != nil {
		return nil, err
	}
	if found == nil {
		return nil, protocolFailure()
	}
	if len(found) > 1 || len(found) == 1 && (found[0].Metadata[ownerMetadata] != key || !providerID.MatchString(found[0].ID)) {
		return nil, &Error{Code: "PROVIDER_OWNERSHIP_UNKNOWN", Message: "The runtime ownership marker could not be matched uniquely.", Status: 502, Uncertain: true}
	}
	return found, nil
}

// ConfirmSandboxAbsent requires the owning team's authenticated detail and
// filtered inventory to agree. An HTTP 404 alone is not a termination receipt.
func (e *E2B) ConfirmSandboxAbsent(ctx context.Context, ref Ref) (bool, error) {
	if _, err := e.owned(ctx, ref); !IsMissing(err) {
		return false, err
	}
	if err := e.VerifyScope(ctx); err != nil {
		return false, err
	}
	found, err := e.findCreationRecords(ctx, ref.CreationKey)
	return err == nil && len(found) == 0, err
}

func (e *E2B) owned(ctx context.Context, ref Ref) (e2bInstance, error) {
	var data e2bInstance
	if !providerID.MatchString(ref.ID) || !providerID.MatchString(ref.CreationKey) {
		return data, protocolFailure()
	}
	err := e.apiRequest(ctx, http.MethodGet, "/sandboxes/"+ref.ID, nil, "", nil, &data, 200)
	if err != nil {
		return e2bInstance{}, err
	}
	if data.ID != ref.ID || data.Metadata[ownerMetadata] != ref.CreationKey {
		return e2bInstance{}, &Error{Code: "PROVIDER_OWNERSHIP_UNKNOWN", Message: "The runtime resource does not match its ownership marker.", Status: 502, Uncertain: true}
	}
	return data, nil
}

func (e *E2B) Get(ctx context.Context, ref Ref) (Instance, error) {
	data, err := e.owned(ctx, ref)
	return data.view(), err
}

func (e *E2B) Connect(ctx context.Context, ref Ref, timeout time.Duration) (Instance, error) {
	data, err := e.owned(ctx, ref)
	if err != nil {
		return Instance{}, err
	}
	if data.State != "running" {
		return data.view(), &Error{Code: "PROVIDER_STATE_CONFLICT", Message: "Connecting requires a running sandbox.", Status: 409}
	}
	deadline := time.Now().Add(timeout)
	seconds, err := remainingE2BTimeout(deadline)
	if err != nil {
		return Instance{}, err
	}
	var connected e2bInstance
	err = e.apiRequest(ctx, http.MethodPost, "/v2/sandboxes/"+ref.ID+"/connect", nil, "", map[string]int{"timeout": seconds}, &connected, 200)
	if err != nil {
		return Instance{}, err
	}
	if connected.ID != ref.ID {
		return Instance{}, protocolFailure()
	}
	return e.ShortenDeadline(ctx, ref, deadline)
}

func (e *E2B) Kill(ctx context.Context, ref Ref) error {
	if _, err := e.owned(ctx, ref); err != nil {
		return err
	}

	return e.apiRequest(ctx, http.MethodDelete, "/sandboxes/"+ref.ID, nil, "", nil, nil, 204)
}

func (e *E2B) guestRequest(ctx context.Context, data e2bInstance, method, path string, query url.Values, body io.Reader) (*http.Request, error) {
	if data.State != "running" || data.EnvdToken == "" {
		return nil, &Error{Code: "GUEST_UNAVAILABLE", Message: "An authenticated running Guest is unavailable.", Status: 409}
	}
	r, err := request(ctx, e.proxy, method, path, query, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("E2b-Sandbox-Id", data.ID)
	r.Header.Set("E2b-Sandbox-Port", envdPort)
	r.Header.Set("X-Access-Token", data.EnvdToken)
	r.SetBasicAuth(e.user, "")
	return r, nil
}

func setEnvdDeadline(r *http.Request, timeout time.Duration) {
	r.Header.Set("Connect-Protocol-Version", "1")
	r.Header.Set("Connect-Timeout-Ms", strconv.FormatInt(max(1, timeout.Milliseconds()), 10))
}
