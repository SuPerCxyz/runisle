package webdriver

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/png"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Request struct {
	Browser, Version, Platform, PlatformVersion string
	AllowedOrigins                              []string
	CaptureConsole                              bool
}

type Capabilities struct {
	Browser         string `json:"browserName"`
	Version         string `json:"browserVersion"`
	Platform        string `json:"platformName"`
	PlatformVersion string `json:"runisle:platformVersion,omitempty"`
	GeckoPlatform   string `json:"moz:platformVersion,omitempty"`
	GeckoDriver     string `json:"moz:geckodriverVersion,omitempty"`
}

type Session struct {
	id           string
	Capabilities Capabilities `json:"capabilities"`
	client       *Client
	origins      map[string]bool
}

type Result struct {
	Provider, Revision, SessionID string
	Observed                      Capabilities
	Screenshot                    []byte
	CleanupConfirmed              bool
	Console                       []ConsoleEntry
	ConsoleUnavailable            string
}

// Run invokes a trusted test controller using the registered endpoint and fixed target origins.
func (c *Client) Run(ctx context.Context, fixed Request, suite func(context.Context, *Session) error) (result Result, outcome error) {
	return c.run(ctx, fixed, nil, suite, true)
}

// RunRecorded persists the known session identity before issuing a test command.
func (c *Client) RunRecorded(ctx context.Context, fixed Request, record func(string) error, suite func(context.Context, *Session) error) (Result, error) {
	return c.run(ctx, fixed, record, suite, true)
}

func (c *Client) ProbeBrowser(ctx context.Context, fixed Request) (Result, error) {
	return c.run(ctx, fixed, nil, func(context.Context, *Session) error { return nil }, false)
}

func (c *Client) run(ctx context.Context, fixed Request, record func(string) error, suite func(context.Context, *Session) error, screenshot bool) (result Result, outcome error) {
	result.Provider, result.Revision = c.config.ID, c.config.Revision
	if suite == nil {
		return result, &Error{Code: "MISSING_SUITE"}
	}
	session, err := c.start(ctx, fixed)
	if session == nil {
		return result, err
	}
	result.SessionID, result.Observed = session.id, session.Capabilities
	defer func() {
		clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		cleanupErr := session.quit(clean)
		result.CleanupConfirmed = cleanupErr == nil
		if cleanupErr != nil {
			outcome = errors.Join(outcome, &Error{Code: "CLEANUP_UNVERIFIED"}, cleanupErr)
		}
	}()
	if record != nil {
		if recordErr := record(session.id); recordErr != nil {
			return result, errors.Join(err, recordErr)
		}
	}
	if err != nil {
		return result, err
	}
	assertion := suite(ctx, session)
	if ctx.Err() != nil {
		return result, errors.Join(assertion, ctx.Err())
	}
	if screenshot {
		if err = session.CheckOrigin(ctx); err == nil {
			result.Screenshot, err = session.screenshot(ctx)
		}
	}
	if err == nil && fixed.CaptureConsole && screenshot {
		result.Console, result.ConsoleUnavailable = session.console(ctx)
		if ctx.Err() != nil {
			return result, errors.Join(assertion, ctx.Err())
		}
		err = session.CheckOrigin(ctx)
	}
	return result, errors.Join(assertion, err)
}

func ValidateRequest(fixed Request) error {
	switch fixed.Browser {
	case "chrome", "firefox", "MicrosoftEdge", "safari", "chromium":
	default:
		return &Error{Code: "UNSUPPORTED_BROWSER"}
	}
	switch fixed.Platform {
	case "linux", "windows", "macos":
	default:
		return &Error{Code: "UNSUPPORTED_PLATFORM"}
	}
	if fixed.Browser == "safari" && fixed.Platform != "macos" || !exact(fixed.Version) ||
		fixed.PlatformVersion != "" && !exact(fixed.PlatformVersion) || len(fixed.AllowedOrigins) == 0 || len(fixed.AllowedOrigins) > 24 {
		return &Error{Code: "INVALID_BROWSER_PLAN"}
	}
	return nil
}

func (c *Client) start(ctx context.Context, fixed Request) (*Session, error) {
	if err := ValidateRequest(fixed); err != nil {
		return nil, err
	}
	session := &Session{client: c, origins: make(map[string]bool, len(fixed.AllowedOrigins))}
	for _, entry := range fixed.AllowedOrigins {
		origin, parsed, err := browserOrigin(entry)
		if err != nil || parsed.Path != "" && parsed.Path != "/" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
			return nil, &Error{Code: "INVALID_TARGET_ORIGIN"}
		}
		session.origins[origin] = true
	}
	platform := fixed.Platform
	if platform == "macos" {
		platform = "mac"
	}
	var opened struct {
		ID           string       `json:"sessionId"`
		Capabilities Capabilities `json:"capabilities"`
	}
	request := map[string]any{"capabilities": map[string]any{"alwaysMatch": map[string]any{
		"browserName": fixed.Browser, "browserVersion": fixed.Version, "platformName": platform, "acceptInsecureCerts": false,
		"timeouts": map[string]int{"implicit": 0, "pageLoad": 15000, "script": 10000}}, "firstMatch": []map[string]string{{}}}}
	if err := c.command(ctx, http.MethodPost, "/session", request, &opened); err != nil {
		var problem *Error
		if errors.As(err, &problem) && (problem.Code == "CREDENTIAL_UNAVAILABLE" || problem.Code == "SESSION_REJECTED") {
			return nil, err
		}
		return nil, errors.Join(&Error{Code: "SESSION_OUTCOME_UNKNOWN"}, err)
	}
	if !safeID.MatchString(opened.ID) {
		return nil, &Error{Code: "SESSION_OUTCOME_UNKNOWN"}
	}
	session.id, session.Capabilities = opened.ID, opened.Capabilities
	if session.Capabilities.PlatformVersion == "" {
		session.Capabilities.PlatformVersion = session.Capabilities.GeckoPlatform
	}
	actual := session.Capabilities
	session.Capabilities.Platform = normalizePlatform(actual.Platform)
	if !strings.EqualFold(actual.Browser, fixed.Browser) || actual.Version != fixed.Version || session.Capabilities.Platform != fixed.Platform ||
		fixed.PlatformVersion != "" && actual.PlatformVersion != fixed.PlatformVersion || actual.PlatformVersion != "" && !exact(actual.PlatformVersion) {
		return session, &Error{Code: "CAPABILITIES_MISMATCH"}
	}
	return session, nil
}

func exact(version string) bool {
	return len(version) != 0 && len(version) <= 128 && version[0] >= '0' && version[0] <= '9' && safeID.MatchString(version)
}

func normalizePlatform(value string) string {
	value = strings.ToLower(value)
	if value == "mac" {
		return "macos"
	}
	return value
}

func browserOrigin(raw string) (string, *url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return "", nil, &Error{Code: "INVALID_TARGET_ORIGIN"}
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	return u.Scheme + "|" + strings.ToLower(u.Hostname()) + "|" + port, u, nil
}

func (s *Session) Navigate(ctx context.Context, target string) error {
	origin, _, err := browserOrigin(target)
	if err != nil || len(target) > 4096 || !s.origins[origin] {
		return &Error{Code: "TARGET_ORIGIN_DENIED"}
	}
	if err := s.command(ctx, http.MethodPost, "/url", map[string]string{"url": target}, nil); err != nil {
		return err
	}
	return s.CheckOrigin(ctx)
}

func (s *Session) CheckOrigin(ctx context.Context) error {
	var observed string
	if err := s.command(ctx, http.MethodGet, "/url", nil, &observed); err != nil {
		return err
	}
	origin, _, err := browserOrigin(observed)
	if err != nil || !s.origins[origin] {
		return &Error{Code: "TARGET_ORIGIN_DENIED"}
	}
	return nil
}

func (c *Client) CloseSession(ctx context.Context, id string) error {
	if !safeID.MatchString(id) {
		return &Error{Code: "INVALID_SESSION_ID"}
	}
	return (&Session{client: c, id: id}).quit(ctx)
}

func (s *Session) Click(ctx context.Context, selector string) error {
	if err := s.CheckOrigin(ctx); err != nil {
		return err
	}
	element, err := s.find(ctx, selector)
	if err != nil {
		return err
	}
	return s.command(ctx, http.MethodPost, "/element/"+element+"/click", struct{}{}, nil)
}

func (s *Session) Text(ctx context.Context, selector string) (string, error) {
	if err := s.CheckOrigin(ctx); err != nil {
		return "", err
	}
	element, err := s.find(ctx, selector)
	if err != nil {
		return "", err
	}
	var result string
	err = s.command(ctx, http.MethodGet, "/element/"+element+"/text", nil, &result)
	return result, err
}

func (s *Session) find(ctx context.Context, selector string) (string, error) {
	if len(selector) == 0 || len(selector) > 1024 {
		return "", &Error{Code: "INVALID_SELECTOR"}
	}
	var element struct {
		ID string `json:"element-6066-11e4-a52e-4f735466cecf"`
	}
	err := s.command(ctx, http.MethodPost, "/element", map[string]string{"using": "css selector", "value": selector}, &element)
	if err == nil && !safeID.MatchString(element.ID) {
		err = &Error{Code: "RESPONSE_UNVERIFIED"}
	}
	return element.ID, err
}

func (s *Session) screenshot(ctx context.Context) ([]byte, error) {
	var content string
	if err := s.command(ctx, http.MethodGet, "/screenshot", nil, &content); err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(content)
	if err != nil || len(data) == 0 || len(data) > 1<<20 {
		return nil, &Error{Code: "SCREENSHOT_UNVERIFIED"}
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 1 || config.Height < 1 || config.Width > 4096 || config.Height > 4096 {
		return nil, &Error{Code: "SCREENSHOT_UNVERIFIED"}
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return nil, &Error{Code: "SCREENSHOT_UNVERIFIED"}
	}
	return data, nil
}

func (s *Session) quit(ctx context.Context) error {
	err := s.command(ctx, http.MethodDelete, "", nil, nil)
	var problem *Error
	if errors.As(err, &problem) && problem.Code == "SESSION_ABSENT" {
		return nil
	}
	return err
}

func (s *Session) command(ctx context.Context, method, route string, input, output any) error {
	return s.client.command(ctx, method, "/session/"+s.id+route, input, output)
}
