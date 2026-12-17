package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"runisle/internal/guestarchive"
)

// These bindings belong to one incarnation. No file payload survives the RPC.
type guestSettings struct {
	mu                       sync.Mutex
	tenant, project, sandbox string
	generation               int64
	fingerprint, files       string
	gateway                  *nativeGateway
}

var configID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func validGuestIdentity(c GuestConfig) bool {
	return configID.MatchString(c.TenantID) && configID.MatchString(c.ProjectID) && configID.MatchString(c.SandboxID) && c.Generation > 0
}
func newSettings(c GuestConfig) *guestSettings {
	return &guestSettings{tenant: c.TenantID, project: c.ProjectID, sandbox: c.SandboxID, generation: c.Generation}
}
func badGuestConfig() *Error {
	return nativeProblem("GUEST_CONFIG_INVALID", "Invalid guest settings.", 422)
}
func guestConflict() *Error {
	return nativeProblem("GUEST_CONFIG_CONFLICT", "The managed HOME file differs from the last confirmed version.", 409)
}
func networkUnavailable() *Error {
	return nativeProblem("GUEST_NETWORK_UNAVAILABLE", "The isolated network could not be verified.", 503)
}
func staleSettings() *Error {
	return nativeProblem("GUEST_CONFIG_STALE", "Guest settings are out of date.", 409)
}

func (c *NativeClient) ApplyGuestConfig(ctx context.Context, ref Ref, cfg GuestConfig) error {
	_, err := c.call(ctx, nativeRequest{Action: "apply_guest_config", Ref: ref, Config: &cfg})
	return err
}

func configDigest(v any) string { b, _ := json.Marshal(v); return guestarchive.FileDigest(b) }

func (n *Native) ApplyGuestConfig(ctx context.Context, ref Ref, c GuestConfig) error {
	vm, err := n.lookup(ref)
	if err != nil {
		return err
	}
	vm.mu.Lock()
	s := vm.settings
	usable := !vm.cleaned && vm.instance.State == "running" && !vm.snapshotting && time.Now().Before(vm.instance.EndAt)
	vm.mu.Unlock()
	if !usable || s == nil || s.tenant != c.TenantID || s.project != c.ProjectID || s.sandbox != c.SandboxID {
		return nativeMissing()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fp := configDigest([]OutboundPolicy{c.Project, c.User})
	if c.Generation < s.generation || c.Generation == s.generation && s.fingerprint != "" && s.fingerprint != fp {
		return staleSettings()
	}
	// Fence old retries even when the newer policy cannot be installed.
	if c.Generation > s.generation {
		s.generation = c.Generation
		s.fingerprint = ""
		if s.gateway != nil {
			s.gateway.revoke()
		}
	}
	if c.NetworkEnabled != (s.gateway != nil) {
		return badGuestConfig()
	}
	if len(c.HomeFiles) > 0 {
		hash := configDigest(c.HomeFiles)
		if s.files != "" && s.files != hash {
			return guestConflict()
		}
		if s.files == "" {
			if s.fingerprint != "" {
				return guestConflict()
			}
			if err := n.installHome(ctx, ref, c.HomeFiles); err != nil {
				return err
			}
			s.files = hash
		}
	}
	if s.gateway != nil {
		if err := s.gateway.apply(ctx, c); err != nil {
			return err
		}
	}
	s.generation = c.Generation
	s.fingerprint = fp
	return nil
}

func missingGuestPath(err error) bool {
	var p *Error
	return errors.As(err, &p) && p.Code == "PROVIDER_NOT_FOUND"
}

// Read one byte at most. ProtectedFiles computes the whole-file digest in the
// Guest and refuses special files, links and excluded directories.
func (n *Native) homeDigest(ctx context.Context, ref Ref, name string) (string, error) {
	f, err := n.ReadFile(ctx, ref, name, 0, 1)
	if missingGuestPath(err) {
		return "", nil
	}
	if err != nil {
		return "", guestConflict()
	}
	return f.SHA256, nil
}

func (n *Native) installHome(ctx context.Context, ref Ref, files []HomeFile) error {
	if len(files) > 16 {
		return badGuestConfig()
	}
	changes := make([]HomeFile, 0, len(files))
	seen := map[string]bool{}
	var size, desired, removed int
	for _, f := range files {
		size += len(f.Content)
		if seen[f.Path] || !ValidHomePath(f.Path) || size > 65536 || !ValidManagedContent(f.Path, f.Content) && f.SHA256 != "" || f.PreviousSHA256 != "" && !guestarchive.ValidDigest(f.PreviousSHA256) {
			return badGuestConfig()
		}
		seen[f.Path] = true
		if f.SHA256 == "" {
			removed++
			if f.Content != "" || f.PreviousSHA256 == "" {
				return badGuestConfig()
			}
		} else {
			desired++
			if f.SHA256 != guestarchive.FileDigest([]byte(f.Content)) {
				return badGuestConfig()
			}
		}
		actual, err := n.homeDigest(ctx, ref, f.Path)
		if err != nil {
			return err
		}
		if f.SHA256 == actual {
			if actual != "" && actual != f.PreviousSHA256 {
				return guestConflict()
			}
			continue
		}
		if actual != "" && actual != f.PreviousSHA256 {
			return guestConflict()
		}
		if actual == "" {
			f.PreviousSHA256 = ""
		}
		changes = append(changes, f)
	}
	if desired > 8 || removed > 8 {
		return badGuestConfig()
	}
	scope := guestarchive.FileDigest([]byte(ref.ID))
	for _, f := range changes {
		tag := configDigest([]string{scope, f.Path, f.SHA256})
		var prior *string
		if f.PreviousSHA256 != "" {
			prior = &f.PreviousSHA256
		}
		if f.SHA256 == "" {
			_, err := n.GuestDirectory(ctx, ref, guestarchive.DirectoryRequest{Action: "delete", Scope: scope, Tag: tag, Path: f.Path, Expected: prior})
			if err != nil {
				return guestConflict()
			}
		} else {
			if err := n.homeDirectories(ctx, ref, scope, path.Dir(f.Path)); err != nil {
				return err
			}
			if _, err := n.WriteFile(ctx, ref, f.Path, tag, prior, []byte(f.Content)); err != nil {
				return guestConflict()
			}
		}
		if got, err := n.homeDigest(ctx, ref, f.Path); err != nil || got != f.SHA256 {
			return guestConflict()
		}
	}
	return nil
}

func (n *Native) homeDirectories(ctx context.Context, ref Ref, scope, parent string) error {
	if parent == "." {
		return nil
	}
	name := "."
	for part := range strings.SplitSeq(parent, "/") {
		name = path.Join(name, part)
		list := guestarchive.DirectoryRequest{Action: "list", Scope: scope, Path: name, Limit: 1}
		if _, err := n.GuestDirectory(ctx, ref, list); err == nil {
			continue
		} else if !missingGuestPath(err) {
			return guestConflict()
		}
		if _, err := n.GuestDirectory(ctx, ref, guestarchive.DirectoryRequest{Action: "mkdir", Scope: scope, Path: name, Tag: configDigest([]string{scope, name, "mkdir"})}); err != nil {
			return guestConflict()
		}
	}
	return nil
}
