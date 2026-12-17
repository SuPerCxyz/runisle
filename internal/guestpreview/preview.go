// Package guestpreview defines the bounded HTTP exchange shared by Guest and
// proxy. A request never carries an authority, a query, or browser headers.
package guestpreview

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

const MaxPageBytes = 512 << 10

type Request struct {
	Execution string
	Port      int
	Path      string
}

type Page struct {
	Type string
	Body []byte
}

func AllowedPort(port int) bool {
	switch port {
	case 3000, 4173, 5173, 8000, 8080, 8888:
		return true
	}
	return false
}

var segment = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9._-]{0,95}$`)

// Restrict non-root resources to static web assets. Never reinterpret a URI,
// follow a redirect, or perform a second round of percent decoding.
func AllowedPath(value string) bool {
	if value == "/" {
		return true
	}
	if len(value) > 256 || !strings.HasPrefix(value, "/") || path.Clean(value) != value {
		return false
	}
	for _, part := range strings.Split(value[1:], "/") {
		if !segment.MatchString(part) {
			return false
		}
	}
	switch strings.ToLower(path.Ext(value)) {
	case ".html", ".htm", ".css", ".txt", ".png", ".jpg", ".jpeg", ".webp":
		return true
	}
	return false
}

func (r Request) Valid() bool {
	return segment.MatchString(r.Execution) && AllowedPort(r.Port) && AllowedPath(r.Path)
}

func (p Page) Valid() bool {
	if len(p.Body) == 0 || len(p.Body) > MaxPageBytes {
		return false
	}
	switch p.Type {
	case "text/html", "text/plain", "text/css":
		return utf8.Valid(p.Body)
	case "image/png", "image/jpeg", "image/webp":
		return http.DetectContentType(p.Body) == p.Type
	}
	return false
}

var unavailable = errors.New("Guest did not return a bounded, allowed web page")

func ReadResponse(response *http.Response) (Page, error) {
	defer response.Body.Close()
	if response.StatusCode != 200 || response.ContentLength > MaxPageBytes || response.Header.Get("Content-Encoding") != "" || response.Uncompressed ||
		len(response.Header.Values("Content-Type")) != 1 {
		return Page{}, unavailable
	}
	typ, params, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		return Page{}, unavailable
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, MaxPageBytes+1))
	page := Page{Type: typ, Body: data}
	if err != nil || !page.Valid() {
		return Page{}, unavailable
	}
	return page, nil
}
