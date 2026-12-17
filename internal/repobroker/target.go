// Package repobroker defines the private contract for read-only Git imports.
package repobroker

import (
	"encoding/base64"
	"net/netip"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Target fixes a destination for the lifetime of a grant. No user-supplied
// command, URL, identity file or SSH option is accepted.
type Target struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	Path        string `json:"repository_path"`
	Fingerprint string `json:"host_key_sha256"`
}

var (
	dnsLabel  = regexp.MustCompile("^[a-zA-Z0-9]([A-Za-z0-9-]{0,61}[a-zA-Z0-9])?$")
	numeric   = regexp.MustCompile("^[0-9.]+$")
	username  = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$")
	component = regexp.MustCompile("^[a-zA-Z0-9_.][a-zA-Z0-9_.-]*$")
)

func (t Target) Valid() bool {
	if t.Port < 1 || t.Port > 65535 || len(t.Host) > 253 || !username.MatchString(t.Username) || len(t.Path) > 256 {
		return false
	}
	if numeric.MatchString(t.Host) {
		a, err := netip.ParseAddr(t.Host)
		if err != nil || !a.Is4() {
			return false
		}
	} else {
		if !strings.Contains(t.Host, ".") || !strings.ContainsAny(strings.ToLower(t.Host[strings.LastIndexByte(t.Host, '.')+1:]), "abcdefghijklmnopqrstuvwxyz") {
			return false
		}
		for _, label := range strings.Split(t.Host, ".") {
			if !dnsLabel.MatchString(label) {
				return false
			}
		}
	}
	for _, part := range strings.Split(strings.TrimPrefix(t.Path, "/"), "/") {
		if !component.MatchString(part) || part == "." || part == ".." {
			return false
		}
	}
	encoded, ok := strings.CutPrefix(t.Fingerprint, "SHA256:")
	if !ok || len(encoded) != 43 {
		return false
	}
	key, err := base64.RawStdEncoding.Strict().DecodeString(encoded)
	return err == nil && len(key) == 32
}

func ValidInput(kind, raw string) bool {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return false
	}
	switch kind {
	case "ssh_password":
		return len(raw) > 0 && len(raw) <= 1024 && !strings.ContainsFunc(raw, unicode.IsControl)
	case "ssh_private_key":
		return len(raw) <= 16384 && strings.HasPrefix(raw, "-----BEGIN OPENSSH PRIVATE KEY-----\n") && strings.HasSuffix(strings.TrimSuffix(raw, "\n"), "\n-----END OPENSSH PRIVATE KEY-----")
	}
	return false
}

// Identity is authenticated with each encrypted value. Toggling availability
// changes the public grant version, but never changes its credential version.
type Identity struct {
	Tenant, User, Project, Access string
	Target                        Target
	Kind                          string
	Revision                      int
}
