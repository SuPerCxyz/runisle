package runtime

import (
	"context"
	"regexp"
	"runisle/internal/guestarchive"
	"strings"
	"time"
	"unicode/utf8"
)

// A deletion carries only Path and PreviousSHA256. All paths are HOME-relative.
type HomeFile struct {
	Path           string `json:"path"`
	Content        string `json:"content,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	PreviousSHA256 string `json:"previous_sha256,omitempty"`
}

type OutboundRule struct {
	Protocol string `json:"protocol"`
	Target   string `json:"target"`
	Port     int    `json:"port,omitempty"`
}

type OutboundPolicy struct {
	Mode  string         `json:"mode"`
	Allow []OutboundRule `json:"allow"`
	Deny  []OutboundRule `json:"deny"`
}

// GuestConfig is carried only by the private Native transport. Lease expiry
// closes all egress regardless of the last policy installed.
type GuestConfig struct {
	HomeFiles      []HomeFile
	Project, User  OutboundPolicy
	Generation     int64
	LeaseUntil     time.Time
	NetworkEnabled bool
	SandboxID      string
	ProjectID      string
	TenantID       string
}

type GuestConfigurator interface {
	ApplyGuestConfig(context.Context, Ref, GuestConfig) error
}

var fileName = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
var allowedSuffix = regexp.MustCompile(`[.](ini|conf|cfg|toml|yaml|yml|json|properties|txt)$`)
var reservedName = regexp.MustCompile(`(?i)(^|/)([.]?(ssh|aws|gnupg|kube|docker|git|env|local|pki|config/autostart|config/systemd)|lost[+]found)(/|$)|secret|credential|password|token|auth[.]|keyring|netrc`)
var forbiddenData = regexp.MustCompile(`(?im)(^\s*#!|-----BEGIN [^-]*PRIVATE KEY|[a-z]+://[^/\s]*@|\b(bearer|basic)\s+\S+|["']?(password|passwd|token|secret|api[_-]?key|access[_-]?key|authorization|credentials?|client[_-]?cert|pre[_-]?command|post[_-]?command|command|exec|script)["']?\s*[:=]|!!python|!<tag:yaml[.]org,2002:python)`)

func ValidHomePath(p string) bool {
	if len(p) > 160 || !guestarchive.ValidGuestFilePath(p) || reservedName.MatchString(p) || (p != ".gitconfig" && !allowedSuffix.MatchString(p)) {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		if !fileName.MatchString(part) {
			return false
		}
	}
	return true
}
func ValidHomeContent(data string) bool {
	return len(data) <= 16384 && utf8.ValidString(data) && !strings.ContainsAny(data, "\x00\ufffd") && !forbiddenData.MatchString(data)
}

// Git can run helpers, includes and hooks. Permit only literal data in known sections.
func ValidManagedContent(path, content string) bool {
	if !ValidHomeContent(content) {
		return false
	}
	if !strings.EqualFold(path, ".gitconfig") {
		return true
	}
	section := ""
	entries := 0
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.ContainsAny(line, "\\\x60\";#!$\x00\r") {
			return false
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(line[1 : len(line)-1])
			switch section {
			case "user", "init", "core", "pull":
				continue
			}
			return false
		}
		key, value, ok := strings.Cut(line, "=")
		value = strings.TrimSpace(value)
		if !ok || value == "" {
			return false
		}
		switch section + "." + strings.ToLower(strings.TrimSpace(key)) {
		case "user.name", "user.email", "init.defaultbranch":
		case "core.autocrlf":
			if value != "true" && value != "false" && value != "input" {
				return false
			}
		case "pull.rebase":
			if value != "true" && value != "false" {
				return false
			}
		default:
			return false
		}
		entries++
	}
	return entries > 0
}
