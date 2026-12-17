package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

// NativeBrowserGuest is the existing Guest channel used to verify a browser image.
type NativeBrowserGuest interface {
	Probe(context.Context, Ref, string) (Readiness, error)
	Exec(context.Context, Ref, Command) (Exit, error)
	ReadFile(context.Context, Ref, string, int, int) (GuestFile, error)
}

type NativeBrowserFixtureSpec struct {
	Ref               Ref
	BuildMarkerSHA256 string
	GuestAgentSHA256  string
	ExecutionTag      string
	Engine, Version   string
	Framework         string
}

type NativeBrowserProof struct {
	Engine, Version, Framework, OS, Arch, Result string
	UID                                          int
	Loopback                                     bool
	ScreenshotSHA256                             string
}

var nativeBrowserExecutionTag = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ObserveNativeBrowser runs the read-only image probe. It proves the installed browser
// and Guest file channel and does not observe an application suite or mark a TestRun passed.
func ObserveNativeBrowser(ctx context.Context, guest NativeBrowserGuest, fixed NativeBrowserFixtureSpec) (NativeBrowserProof, error) {
	result := NativeBrowserProof{}
	if !nativeDigest.MatchString(fixed.GuestAgentSHA256) || !nativeDigest.MatchString(fixed.BuildMarkerSHA256) ||
		!nativeBrowserExecutionTag.MatchString(fixed.ExecutionTag) || fixed.Version == "" || fixed.Framework == "" ||
		(fixed.Engine != "chromium" && fixed.Engine != "firefox" && fixed.Engine != "webkit") {
		return result, errors.New("a fixed Native image, browser and execution tag are required")
	}
	ready, err := guest.Probe(ctx, fixed.Ref, fixed.BuildMarkerSHA256)
	if err != nil {
		return result, err
	}
	if !ready.BuildVerified || !ready.GuestAgentReady || ready.GuestAgentSHA256 != fixed.GuestAgentSHA256 {
		return result, errors.New("the Guest image or Agent does not match the fixed browser probe")
	}
	exit, err := guest.Exec(ctx, fixed.Ref, Command{Executable: "/usr/bin/node", Directory: "/workspace",
		Args: []string{"/opt/runisle-browser/fixture.cjs", fixed.Engine, fixed.ExecutionTag}, Tag: fixed.ExecutionTag, Timeout: 32 * time.Second,
		Env: map[string]string{"PLAYWRIGHT_BROWSERS_PATH": "/ms-playwright", "LANG": "C.UTF-8"}})
	if err != nil {
		return result, err
	}
	if exit.Code != 0 || exit.Truncated {
		return result, errors.New("the pinned Guest browser probe did not complete successfully")
	}
	if err := json.Unmarshal([]byte(exit.Stdout), &result); err != nil {
		return result, err
	}
	if result.Engine != fixed.Engine || result.Framework != fixed.Framework || result.Version != fixed.Version ||
		result.OS != "linux" || result.Arch != "x64" || result.UID != 1000 || !result.Loopback || result.Result != "passed" {
		return result, errors.New("the observed browser differs from the fixed specification")
	}
	screenshot, err := guest.ReadFile(ctx, fixed.Ref, "proof-"+fixed.ExecutionTag+".png", 0, 1<<20)
	if err != nil {
		return result, err
	}
	digest := sha256.Sum256(screenshot.Content)
	result.ScreenshotSHA256 = hex.EncodeToString(digest[:])
	if screenshot.SHA256 != result.ScreenshotSHA256 || int64(len(screenshot.Content)) != screenshot.Size ||
		!bytes.HasPrefix(screenshot.Content, []byte("\x89PNG\r\n\x1a\n")) {
		return NativeBrowserProof{}, errors.New("browser screenshot bytes do not match the Guest receipt")
	}
	return result, nil
}
