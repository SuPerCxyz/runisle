package httpapi

import (
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"runisle/contracts"
	"runisle/internal/platform"
)

const webCookie = "__Host-runisle_session"

type webConfig struct {
	tenant, token string
	origins       map[string]bool
}

func NewWeb(service *platform.Service, schemas *contracts.Registry, log *slog.Logger, tenant, origins, token string) (http.Handler, error) {
	if !platform.ValidID(tenant) || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(token) {
		return nil, errors.New("invalid web login configuration")
	}
	cfg := webConfig{tenant, token, map[string]bool{}}
	for _, value := range strings.Split(origins, ",") {
		u, err := url.Parse(value)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || value != "https://"+strings.ToLower(u.Host) || cfg.origins[value] {
			return nil, errors.New("invalid web login origin")
		}
		cfg.origins[value] = true
	}
	return newAPI(service, schemas, log, cfg), nil
}

func exactHeader(r *http.Request, key, value string) bool {
	return len(r.Header.Values(key)) == 1 && r.Header.Get(key) == value
}

func (cfg webConfig) trusted(r *http.Request) bool {
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	origin := r.Header.Get("X-RunIsle-Proxy-Origin")
	site := r.Header.Get("Sec-Fetch-Site")
	if err != nil || !net.ParseIP(remote).IsLoopback() || !cfg.origins[origin] || !exactHeader(r, "X-RunIsle-Proxy-Origin", origin) ||
		!exactHeader(r, "X-RunIsle-Console", "1") || len(r.Header.Values("X-RunIsle-Proxy-Token")) != 1 ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-RunIsle-Proxy-Token")), []byte(cfg.token)) != 1 ||
		len(r.Header.Values("Sec-Fetch-Site")) > 1 || site != "" && site != "same-origin" {
		return false
	}
	return (r.Method == "GET" && len(r.Header.Values("Origin")) == 0) || exactHeader(r, "Origin", origin)
}

func (s *Server) principal(r *http.Request, action string) (platform.Actor, error) {
	var empty platform.Actor
	auth := r.Header.Values("Authorization")
	web := strings.HasPrefix(action, "web.")
	if len(auth) > 1 || len(auth) > 0 && len(r.Header.Values("Cookie")) > 0 {
		return empty, platform.Forbidden()
	}
	if web && (!s.web.trusted(r) || r.URL.RawQuery != "") {
		return empty, platform.Forbidden()
	}
	if len(auth) > 0 {
		if web && action != "web.reset" {
			return empty, platform.Forbidden()
		}
		if exactHeader(r, "X-RunIsle-Console", "1") && !consoleAction(action) {
			return empty, platform.Forbidden()
		}
		scheme, token, ok := strings.Cut(auth[0], " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			return empty, platform.Unauthorized()
		}
		a, err := s.service.Authenticate(r.Context(), token)
		if err == nil && web && a.TenantID != s.web.tenant {
			return empty, platform.Forbidden()
		}
		return a, err
	}
	if action == "web.login" {
		return empty, nil
	}
	cookies := r.CookiesNamed(webCookie)
	if len(cookies) != 1 {
		return empty, platform.Unauthorized()
	}
	if !s.web.trusted(r) {
		return empty, platform.Forbidden()
	}
	session, err := s.service.WebAuthenticate(r.Context(), s.web.tenant, r.Header.Get("X-RunIsle-Proxy-Origin"), cookies[0].Value)
	if err != nil {
		return empty, err
	}
	if action != "web.session" || len(r.Header.Values("X-CSRF-Token")) != 0 {
		if len(r.Header.Values("X-CSRF-Token")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(session.CSRF)) != 1 {
			return empty, platform.Forbidden()
		}
	}
	if action != "web.session" && action != "web.password" && action != "web.logout" {
		if session.MustChange {
			return empty, &platform.Error{Code: "PASSWORD_CHANGE_REQUIRED", Message: "Change the temporary password first.", Status: 403}
		}
		if !consoleAction(action) {
			return empty, platform.Forbidden()
		}
	}
	return session.Actor, nil
}

func sessionCookie(w http.ResponseWriter, token string, expiry time.Time) {
	c := &http.Cookie{Name: webCookie, Value: token, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, Expires: expiry}
	if token == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

func (s *Server) login(w http.ResponseWriter, r request) (response, error) {
	in, err := body[struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}](r)
	if err != nil {
		return response{}, err
	}
	sess, token, err := s.service.WebLogin(r.Context(), s.web.tenant, r.Header.Get("X-RunIsle-Proxy-Origin"), in.Username, in.Password, r.ID)
	if err != nil {
		return response{}, err
	}
	sessionCookie(w, token, sess.ExpiresAt)
	return response{200, sess, 0}, nil
}

func (s *Server) webSession(_ http.ResponseWriter, r request) (response, error) {
	cookie, err := r.Cookie(webCookie)
	if err != nil {
		return response{}, platform.Unauthorized()
	}
	sess, err := s.service.WebAuthenticate(r.Context(), s.web.tenant, r.Header.Get("X-RunIsle-Proxy-Origin"), cookie.Value)
	return response{200, sess, 0}, err
}

func (s *Server) logout(w http.ResponseWriter, r request) (response, error) {
	if r.ContentLength != 0 {
		return response{}, platform.Invalid("Logout requires an empty request.")
	}
	if err := s.service.WebLogout(r.Context(), r.command()); err != nil {
		return response{}, err
	}
	sessionCookie(w, "", time.Time{})
	return response{200, map[string]bool{"logged_out": true}, 0}, nil
}

func (s *Server) changePassword(w http.ResponseWriter, r request) (response, error) {
	in, err := body[struct {
		Old string `json:"current_password"`
		New string `json:"new_password"`
	}](r)
	if err != nil {
		return response{}, err
	}
	if err = s.service.ChangeWebPassword(r.Context(), r.command(), in.Old, in.New); err != nil {
		return response{}, err
	}
	sessionCookie(w, "", time.Time{})
	return response{200, map[string]bool{"changed": true}, 0}, nil
}

func (s *Server) resetPassword(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	in, err := body[struct {
		Username string `json:"username"`
		Password string `json:"temporary_password"`
		Version  *int   `json:"expected_password_version"`
	}](r)
	if err != nil {
		return response{}, err
	}
	if in.Version == nil || *in.Version < 0 {
		return response{}, platform.Invalid("Expected password version is required.")
	}
	user, err := s.service.SetWebPassword(r.Context(), r.command(), r.PathValue("id"), in.Username, in.Password, *version, *in.Version)
	return response{200, user, user.Version}, err
}

var loginName = schema{"type": "string", "pattern": `^[a-z][a-z0-9_.-]{2,31}$`}

func (s *Server) webRoutes(mux *http.ServeMux) {
	password := schema{"type": "string", "minLength": 12, "maxLength": 128, "writeOnly": true}
	for _, entry := range []struct {
		method, path, action string
		body                 schema
		handler              endpoint
	}{
		{"POST", "/auth/login", "web.login", closedObject(schema{"username": loginName, "password": password}, nil), s.login},
		{"GET", "/auth/session", "web.session", nil, s.webSession},
		{"POST", "/auth/password", "web.password", closedObject(schema{"current_password": password, "new_password": password}, nil), s.changePassword},
		{"POST", "/auth/logout", "web.logout", nil, s.logout},
		{"PUT", "/users/{id}/password", "web.reset", closedObject(schema{"username": loginName, "temporary_password": password, "expected_password_version": nonnegative}, nil), s.resetPassword},
	} {
		path := "/api/v1" + entry.path
		s.handleSized(mux, entry.method+" "+path, entry.action, "", 200, false, entry.action == "web.reset", entry.body, 4096, entry.handler)
		op := s.api[path][strings.ToLower(entry.method)].(schema)
		op["parameters"] = append(op["parameters"].([]schema), parameter("X-RunIsle-Console", "header", true, stringEnum("1")))
		op["description"] = "Requires the trusted HTTPS console proxy and exact same-origin writes. Web sessions expire after eight hours."
		switch entry.action {
		case "web.login":
			op["security"] = []schema{}
		case "web.session":
			op["security"] = []schema{{"webSession": []string{}}}
		case "web.reset":
		default:
			op["security"] = []schema{{"webSession": []string{}, "webCSRF": []string{}}}
		}
	}
}
