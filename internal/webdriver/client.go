// Package webdriver connects trusted orchestration code to a registered WebDriver endpoint.
package webdriver

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

const maxResponseBytes = 2 << 20

var safeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
var endpointPath = regexp.MustCompile(`^(?:/[A-Za-z0-9._~-]+)*$`)

type Config struct {
	ID            string `json:"provider_id"`
	Revision      string `json:"provider_revision_id"`
	Endpoint      string `json:"endpoint"`
	CredentialRef string `json:"credential_ref,omitempty"`
	CAFile        string `json:"ca_file,omitempty"`
}

// CredentialResolver retrieves a server-owned bearer credential by its reference.
type CredentialResolver func(context.Context, string) (string, error)

type Client struct {
	config     Config
	endpoint   url.URL
	http       *http.Client
	credential CredentialResolver
}

type Error struct {
	Code string
}

func (e *Error) Error() string { return "WebDriver: " + e.Code }

func New(config Config, credential CredentialResolver) (*Client, error) {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 5 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second, IdleConnTimeout: 20 * time.Second, MaxIdleConnsPerHost: 2}
	if config.CAFile != "" {
		ca, err := os.ReadFile(config.CAFile)
		if err != nil {
			return nil, &Error{Code: "INVALID_CA"}
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(ca) {
			return nil, &Error{Code: "INVALID_CA"}
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	return newClient(config, credential, transport)
}

func newClient(config Config, credential CredentialResolver, transport http.RoundTripper) (*Client, error) {
	endpoint, err := url.Parse(config.Endpoint)
	if err != nil || !safeID.MatchString(config.ID) || !safeID.MatchString(config.Revision) ||
		endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Opaque != "" ||
		endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || endpoint.RawPath != "" {
		return nil, &Error{Code: "INVALID_ENDPOINT"}
	}
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/")
	if !endpointPath.MatchString(endpoint.Path) || endpoint.Path != "" && path.Clean(endpoint.Path) != endpoint.Path {
		return nil, &Error{Code: "INVALID_ENDPOINT"}
	}
	if config.CredentialRef != "" && (!safeID.MatchString(config.CredentialRef) || credential == nil) {
		return nil, &Error{Code: "INVALID_CREDENTIAL_REF"}
	}
	return &Client{config: config, endpoint: *endpoint, credential: credential,
		http: &http.Client{Transport: transport, Timeout: 25 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *Client) Probe(ctx context.Context) error {
	var status struct {
		Ready bool `json:"ready"`
	}
	if err := c.command(ctx, http.MethodGet, "/status", nil, &status); err != nil {
		return err
	}
	if !status.Ready {
		return &Error{Code: "ENDPOINT_NOT_READY"}
	}
	return nil
}

func (c *Client) command(ctx context.Context, method, route string, input, output any) error {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	endpoint := c.endpoint
	endpoint.Path += route
	request, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
	if err != nil {
		return &Error{Code: "INVALID_REQUEST"}
	}
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	var credential string
	if c.config.CredentialRef != "" {
		secret, err := c.credential(ctx, c.config.CredentialRef)
		if err != nil || !safeBearer(secret) {
			return &Error{Code: "CREDENTIAL_UNAVAILABLE"}
		}
		credential = secret
		request.Header.Set("Authorization", "Bearer "+secret)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return errors.Join(&Error{Code: "TRANSPORT_UNCERTAIN"}, ctx.Err())
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return &Error{Code: "REDIRECT_REJECTED"}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return &Error{Code: "RESPONSE_UNVERIFIED"}
	}
	var envelope struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Value == nil {
		return &Error{Code: "RESPONSE_UNVERIFIED"}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var problem struct {
			Code string `json:"error"`
		}
		if json.Unmarshal(envelope.Value, &problem) == nil {
			switch problem.Code {
			case "invalid session id":
				if response.StatusCode == http.StatusNotFound {
					return &Error{Code: "SESSION_ABSENT"}
				}
			case "session not created":
				return &Error{Code: "SESSION_REJECTED"}
			case "no such element":
				return &Error{Code: "ELEMENT_MISSING"}
			case "timeout", "script timeout":
				return &Error{Code: "COMMAND_TIMED_OUT"}
			}
		}
		return &Error{Code: fmt.Sprintf("ENDPOINT_HTTP_%d", response.StatusCode)}
	}
	if output == nil {
		if string(envelope.Value) != "null" {
			return &Error{Code: "RESPONSE_UNVERIFIED"}
		}
	} else if err := json.Unmarshal(envelope.Value, output); err != nil {
		return &Error{Code: "RESPONSE_UNVERIFIED"}
	}
	if entries, ok := output.(*[]ConsoleEntry); ok && credential != "" {
		for _, entry := range *entries {
			if strings.Contains(entry.Message, credential) {
				return &Error{Code: "RESPONSE_UNVERIFIED"}
			}
		}
	}
	return nil
}

func safeBearer(value string) bool {
	if len(value) < 1 || len(value) > 4096 {
		return false
	}
	for _, c := range value {
		if c <= ' ' || c >= 127 {
			return false
		}
	}
	return true
}
