package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"regexp"
	"strings"

	"runisle/internal/runtime"
)

type HomeInput struct {
	Path    string  `json:"path"`
	Content *string `json:"content,omitempty"`
	SHA256  string  `json:"sha256,omitempty"`
}
type GuestSettingsInput struct {
	Inherit          *bool                   `json:"inherit_personal,omitempty"`
	Variables        *[]VariableInput        `json:"variables,omitempty"`
	SkipFiles        *[]string               `json:"exclude_files,omitempty"`
	SkipVariables    *[]string               `json:"exclude_variables,omitempty"`
	HomeFiles        *[]HomeInput            `json:"home_files,omitempty"`
	Outbound         *runtime.OutboundPolicy `json:"outbound,omitempty"`
	OutboundPolicyID string                  `json:"outbound_policy_id,omitempty"`
}
type ProjectOutboundInput struct {
	Enabled          bool                   `json:"enabled"`
	Outbound         runtime.OutboundPolicy `json:"outbound"`
	OutboundPolicyID string                 `json:"outbound_policy_id"`
	outboundProvided bool
}

func (in ProjectOutboundInput) inlineOutboundProvided() bool {
	return in.outboundProvided || in.Outbound.Mode != "" || len(in.Outbound.Allow) > 0 || len(in.Outbound.Deny) > 0
}

type HomeFileInfo struct {
	Path   string `json:"path"`
	Size   int    `json:"size_bytes"`
	SHA256 string `json:"sha256"`
}

func offlinePolicy() runtime.OutboundPolicy {
	return runtime.OutboundPolicy{Mode: "disabled", Allow: []runtime.OutboundRule{}, Deny: []runtime.OutboundRule{}}
}

func defaultOutboundPolicy() runtime.OutboundPolicy {
	return runtime.OutboundPolicy{Mode: "business", Allow: []runtime.OutboundRule{}, Deny: []runtime.OutboundRule{}}
}

func cloneOutboundPolicy(p runtime.OutboundPolicy) runtime.OutboundPolicy {
	return runtime.OutboundPolicy{
		Mode:  p.Mode,
		Allow: append([]runtime.OutboundRule{}, p.Allow...),
		Deny:  append([]runtime.OutboundRule{}, p.Deny...),
	}
}

// A new standard Native sandbox starts from the project ceiling without
// widening it. Disabled projects keep new sandboxes offline. Prefer the
// shared/built-in reference; legacy inline project caps keep an inline copy.
func defaultOutboundSelection(p ProjectOutbound) (string, *runtime.OutboundPolicy) {
	if !p.Enabled {
		return OutboundPolicyOfflineID, nil
	}
	switch p.Outbound.Mode {
	case "business":
		return OutboundPolicyPublicID, nil
	case "allowlist":
		if p.OutboundPolicyID != "" {
			return p.OutboundPolicyID, nil
		}
		policy := cloneOutboundPolicy(p.Outbound)
		return "", &policy
	default:
		return OutboundPolicyOfflineID, nil
	}
}

func canDefaultGuestOutbound(provider runtime.Provider, owner *string, workspaceID string, input CreateSandbox) bool {
	if owner == nil || workspaceID != "" || provider == nil || provider.Kind() != runtime.NativeKind {
		return false
	}
	if valueOrEmpty(input.IdleAction) == "hibernate" || valueOrEmpty(input.IdleAction) == "pause" {
		return false
	}
	_, ok := provider.(runtime.GuestConfigurator)
	return ok
}

var dnsLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

func validTarget(r runtime.OutboundRule) bool {
	if r.Protocol == "icmp" {
		if r.Port != 0 {
			return false
		}
	} else if (r.Protocol != "tcp" && r.Protocol != "udp") || r.Port < 1 || r.Port > 65535 {
		return false
	}
	if a, err := netip.ParseAddr(r.Target); err == nil {
		return a.Is4() && !a.IsUnspecified() && !a.IsMulticast()
	}
	if p, err := netip.ParsePrefix(r.Target); err == nil {
		return p.Addr().Is4() && p == p.Masked() && (p.Bits() > 0 || p.Addr().IsUnspecified())
	}
	labels := strings.Split(r.Target, ".")
	if r.Protocol != "tcp" || len(r.Target) > 253 || len(labels) < 2 || !strings.ContainsAny(labels[len(labels)-1], "abcdefghijklmnopqrstuvwxyz") {
		return false
	}
	for _, v := range labels {
		if !dnsLabel.MatchString(v) {
			return false
		}
	}
	return true
}
func validateOutbound(p *runtime.OutboundPolicy) error {
	if p.Allow == nil {
		p.Allow = []runtime.OutboundRule{}
	}
	if p.Deny == nil {
		p.Deny = []runtime.OutboundRule{}
	}
	if len(p.Allow) > 32 || len(p.Deny) > 32 {
		return Invalid("At most 32 rules per list.")
	}
	switch p.Mode {
	case "disabled":
		if len(p.Allow)+len(p.Deny) > 0 {
			return Invalid("Disabled policy must be empty.")
		}
	case "allowlist":
		if len(p.Allow) == 0 {
			return Invalid("Specify allowed destinations.")
		}
	case "business":
		if len(p.Allow) > 0 {
			return Invalid("Use an allowlist to restrict business destinations.")
		}
	default:
		return Invalid("Unknown outbound policy.")
	}
	for _, rules := range [][]runtime.OutboundRule{p.Allow, p.Deny} {
		seen := map[runtime.OutboundRule]bool{}
		for i := range rules {
			r := &rules[i]
			r.Target = strings.ToLower(r.Target)
			if seen[*r] || !validTarget(*r) {
				return Invalid("Invalid or duplicate outbound rule.")
			}
			seen[*r] = true
		}
	}
	return nil
}

func homeFiles(in []HomeInput, old []runtime.HomeFile) ([]runtime.HomeFile, error) {
	if len(in) > 8 {
		return nil, Invalid("At most eight HOME files.")
	}
	out := make([]runtime.HomeFile, 0, len(in))
	total := 0
	for _, f := range in {
		if !runtime.ValidHomePath(f.Path) {
			return nil, Invalid("Unsupported HOME path.")
		}
		for _, v := range out {
			p, q := strings.ToLower(v.Path)+"/", strings.ToLower(f.Path)+"/"
			if strings.HasPrefix(p, q) || strings.HasPrefix(q, p) {
				return nil, Invalid("HOME paths conflict.")
			}
		}
		var value runtime.HomeFile
		if f.Content == nil {
			for _, v := range old {
				if f.Path == v.Path && f.SHA256 == v.SHA256 {
					value = v
					break
				}
			}
			if value.Path == "" {
				return nil, conflicts("HOME_FILE_CONFLICT", "The retained file does not match.")
			}
		} else {
			data := *f.Content
			if f.SHA256 != "" || !runtime.ValidManagedContent(f.Path, data) || !json.Valid([]byte(data)) && strings.HasSuffix(f.Path, ".json") {
				return nil, Invalid("Only bounded non-sensitive configuration text is supported.")
			}
			sum := sha256.Sum256([]byte(data))
			value = runtime.HomeFile{Path: f.Path, Content: data, SHA256: hex.EncodeToString(sum[:])}
		}
		total += len(value.Content)
		if total > 65536 {
			return nil, Invalid("HOME files exceed 64 KiB.")
		}
		out = append(out, value)
	}
	return out, nil
}

func DecodeProjectOutbound(fields map[string]any) (ProjectOutboundInput, error) {
	var in ProjectOutboundInput
	data, err := json.Marshal(fields)
	if err != nil || json.Unmarshal(data, &in) != nil {
		return in, Invalid("Invalid project outbound policy.")
	}
	if raw, ok := fields["outbound"]; ok && raw != nil {
		in.outboundProvided = true
	}
	return in, nil
}
func DecodeGuestSettings(fields map[string]any) (GuestSettingsInput, error) {
	var in GuestSettingsInput
	data, err := json.Marshal(fields)
	if err != nil || json.Unmarshal(data, &in) != nil {
		return in, Invalid("Invalid sandbox settings.")
	}
	return in, nil
}
