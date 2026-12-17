package platform

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"runisle/internal/runtime"
)

type probeEnvironmentFixture struct {
	runtime.Provider
	kind     string
	captured runtime.Command
}

func (p *probeEnvironmentFixture) Kind() string { return p.kind }
func (p *probeEnvironmentFixture) Exec(_ context.Context, _ runtime.Ref, c runtime.Command) (runtime.Exit, error) {
	p.captured = c
	return runtime.Exit{Stdout: "go version go1.25.0 linux/amd64\n"}, nil
}

func TestNativeProbeIsolation(t *testing.T) {
	fixture := &probeEnvironmentFixture{kind: runtime.NativeKind}
	for _, spec := range imageToolProbes {
		observeImageTool(t.Context(), fixture, runtime.Ref{}, spec)
		c := fixture.captured
		if c.Directory != "/workspace" || c.Env["HOME"] != "/sys/runisle-probe" ||
			c.Env["XDG_CONFIG_HOME"] != c.Env["HOME"] || c.Env["XDG_CACHE_HOME"] != c.Env["HOME"] ||
			c.Env["GOENV"] != "off" || c.Env["GOWORK"] != "off" || c.Env["GOTOOLCHAIN"] != "local" {
			t.Fatalf("unisolated automatic probe for %s", spec.executable)
		}
	}
	fixture.kind = runtime.E2BKind
	runImageProbe(t.Context(), fixture, runtime.Ref{}, "/usr/bin/go", "version")
	if fixture.captured.Directory != "/" || len(fixture.captured.Env) != 2 {
		t.Fatal("unrelated E2B defaults changed")
	}
	in := GuestAction{Executable: "/usr/bin/go", WorkingDir: "/workspace", Environment: map[string]string{"XDG_CONFIG_HOME": "/workspace/.config"}}
	out, err := activateEnvironmentTool(in, environmentPlanRecord{})
	if err != nil || out.Environment["XDG_CONFIG_HOME"] != "/workspace/.config" || out.Environment["HOME"] != "" {
		t.Fatal("ordinary execution inherited probe options")
	}
}

func TestNativeGoProbeCleanWorkspace(t *testing.T) {
	source := os.Getenv("RUNISLE_TEST_GO_ROOTS")
	if source == "" {
		t.Skip("set RUNISLE_TEST_GO_ROOTS to unpacked official go1.24.0 and go1.25.0 directories")
	}
	for _, which := range []struct{ version, sha string }{
		{"1.24.0", "97788e7e91584bda693b8dc669c58ba3346cfd50de241aecba27ddd68d8098ff"},
		{"1.25.0", "b93cdfdbc72f1afc3f21498c80bf3d155a44a9b95e2d690c940511051574bc25"},
	} {
		t.Run(which.version, func(t *testing.T) {
			exe := filepath.Join(source, "go"+which.version, "bin", "go")
			data, err := os.ReadFile(exe)
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != which.sha {
				t.Fatal("unrecognized local Go archive binary")
			}
			provider := &probeEnvironmentFixture{kind: runtime.NativeKind}
			runImageProbe(t.Context(), provider, runtime.Ref{}, "/usr/bin/go", "version")
			env := provider.captured.Env
			for _, legacy := range []bool{true, false} {
				home := t.TempDir()
				marker := filepath.Join(home, ".config", "user.txt")
				if err := os.Mkdir(filepath.Dir(marker), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(marker, []byte("user content"), 0600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), exe, provider.captured.Args...)
				cmd.Dir = home
				cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + t.TempDir()}
				for k, v := range env {
					if !legacy || k == "LANG" || k == "GOTOOLCHAIN" {
						cmd.Env = append(cmd.Env, k+"="+v)
					}
				}
				output, err := cmd.Output()
				if err != nil || parseImageToolVersion("go", string(output)) != which.version {
					t.Fatal("Go probe failed", err)
				}
				count := 0
				err = filepath.WalkDir(home, func(path string, d os.DirEntry, e error) error {
					if e != nil {
						return e
					}
					if path == home || path == marker || path == filepath.Dir(marker) {
						return nil
					}
					if !legacy || !strings.HasPrefix(path, filepath.Join(home, ".config", "go")) {
						t.Errorf("unexpected probe mutation %s", filepath.Base(path))
					}
					if !d.IsDir() {
						count++
					}
					return nil
				})
				text, read := os.ReadFile(marker)
				if err != nil || read != nil || string(text) != "user content" {
					t.Fatal("user config was lost")
				}
				t.Logf("legacy=%t extra_files=%d user_file_unchanged=true", legacy, count)
				if legacy && count == 0 {
					t.Fatal("original telemetry writes were not reproduced")
				}
			}
		})
	}
}
