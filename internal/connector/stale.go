package connector

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"time"

	"runisle/internal/platform"
)

// A preview is advisory. Never replace the caller's base, return paths in an
// error, submit a manifest or try to resolve a conflict by choosing a side.
type directoryComparison struct {
	localOnly, incomingOnly, identical, conflicts int
	invalidTree                                   bool
}

func (v directoryComparison) stale() error {
	err := platform.StaleVersion()
	err.Message += fmt.Sprintf(" Read-only directory comparison: local_only=%d incoming_only=%d same_change=%d conflicts=%d", v.localOnly, v.incomingOnly, v.identical, v.conflicts)
	if v.invalidTree {
		err.Message += " tree_conflict=1"
	}
	err.Message += " Preserve both versions and review the incoming revision before selecting a new base."
	return err
}

// The full file hash, size, mode and type describe the file. Different
// transfer chunk sizes do not constitute a content conflict.
func sameEntry(a, b platform.File) bool {
	return a.Path == b.Path && a.SHA256 == b.SHA256 && a.Size == b.Size && a.Mode == b.Mode && a.LinkTarget == b.LinkTarget
}

func compareDirectories(base, local, incoming []platform.File, policy Policy) directoryComparison {
	names := make(map[string]struct{})
	index := func(files []platform.File) map[string]platform.File {
		result := make(map[string]platform.File, len(files))
		for _, f := range files {
			if policy.ignored(f.Path) != "" {
				continue
			}
			names[f.Path] = struct{}{}
			result[f.Path] = f
		}
		return result
	}
	old, left, right := index(base), index(local), index(incoming)
	var result directoryComparison
	candidate := maps.Clone(right)
	for name := range names {
		a, l, r := old[name], left[name], right[name]
		switch {
		case sameEntry(l, a):
			if !sameEntry(r, a) {
				result.incomingOnly++
			}
		case sameEntry(l, r):
			result.identical++
		case !sameEntry(r, a):
			result.conflicts++
		default:
			result.localOnly++
			if l.Path == "" {
				delete(candidate, name)
			} else {
				candidate[name] = l
			}
		}
	}
	// Independent additions may still create a file/child collision or a
	// combined link chain escaping this source. No candidate leaves memory.
	for _, f := range incoming {
		// Unselected input is retained by changes() and must also be respected
		// when checking the shape of the combined directory.
		if policy.ignored(f.Path) != "" {
			candidate[f.Path] = f
		}
	}
	result.invalidTree = result.conflicts == 0 && platform.ValidateSourceManifest(slices.Collect(maps.Values(candidate))) != nil
	return result
}

// Re-open and check the named grant before disclosing any comparison.
// Pin the original directory for both content scans.
func (c *Client) staleDirectory(ctx context.Context, input DirectorySync, root *os.Root, current platform.Project) error {
	stale := platform.StaleVersion()
	if input.SourceID == "" || current.RevisionID == nil || !platform.ValidID(*current.RevisionID) || current.Version < 1 {
		return stale
	}
	project := "/projects/" + url.PathEscape(input.ProjectID)
	get := func(path string, value any) error {
		return c.call(ctx, request{method: http.MethodGet, path: path, status: http.StatusOK}, value)
	}
	writable := func() bool {
		var access platform.ProjectAccess
		if get(project+"/access?limit=1", &access) != nil || access.ProjectID != input.ProjectID || access.State != "active" || !access.CanWrite || access.Version != current.Version {
			return false
		}
		if grant := input.binding; grant != nil {
			actual, err := c.readGrant(grant.input)
			if err != nil || !reflect.DeepEqual(actual, grant) {
				return false
			}
			if _, err := c.resolveGrant(ctx, actual); err != nil || !actual.Binding.Expires.After(time.Now()) {
				return false
			}
		}
		return true
	}
	manifest := func(revision string) (m platform.SourceManifest, ok bool) {
		err := get(project+"/revisions/"+url.PathEscape(revision)+"/sources/"+url.PathEscape(input.SourceID), &m)
		return m, err == nil && m.SourceID == input.SourceID && m.SourceType == "directory" && m.RepositoryID == "" && platform.ValidID(m.RevisionID) &&
			(m.MountPath == "." || validPath(m.MountPath)) && m.Files != nil && platform.ValidateSourceManifest(m.Files) == nil
	}
	if !writable() {
		return stale
	}
	base, ok := manifest(input.BaseRevisionID)
	if !ok || input.MountPath != "" && input.MountPath != base.MountPath {
		return stale
	}
	incoming, ok := manifest(*current.RevisionID)
	if !ok || base.MountPath != incoming.MountPath || (base.RevisionID == incoming.RevisionID && !reflect.DeepEqual(base, incoming)) {
		return stale
	}
	if !input.sameRoot(root) {
		return stale
	}
	before, err := scan(ctx, root, input.Policy, nil)
	if err != nil {
		return stale
	}
	comparison := compareDirectories(base.Files, before.Files, incoming.Files, input.Policy)
	var projectNow platform.Project
	if get(project, &projectNow) != nil || projectNow.ID != current.ID || projectNow.Kind != current.Kind || projectNow.State != "active" ||
		projectNow.Version != current.Version || projectNow.RevisionID == nil || *projectNow.RevisionID != *current.RevisionID {
		return stale
	}

	if git, err := gitDirectory(root); err != nil || git || !input.sameRoot(root) {
		return stale
	}
	after, err := scan(ctx, root, input.Policy, nil)
	if err != nil || !sameSnapshot(before, after) || !writable() || ctx.Err() != nil {
		return stale
	}
	if !input.sameRoot(root) {
		return stale
	}
	if git, err := gitDirectory(root); err != nil || git {
		return stale
	}
	for name, info := range after.entries {
		now, err := root.Lstat(name)
		if err != nil || !sameFile(info, now) || ctx.Err() != nil {
			return stale
		}
	}
	if ctx.Err() != nil || input.binding != nil && !input.binding.Binding.Expires.After(time.Now()) {
		return stale
	}
	return comparison.stale()
}

func (input DirectorySync) open() (*os.Root, error) {
	if input.binding != nil {
		return input.binding.open()
	}
	return openDirectory(input.Root)
}

func (input DirectorySync) sameRoot(root *os.Root) bool {
	reopened, err := input.open()
	if err != nil {
		return false
	}
	defer reopened.Close()
	first, err := root.Stat(".")
	if err != nil {
		return false
	}
	latest, err := reopened.Stat(".")
	return err == nil && os.SameFile(first, latest)
}
