package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

type matrixGuestFixture struct {
	runtime.Provider
	mu             sync.Mutex
	root           string
	png            []byte
	instances      map[string]runtime.Instance
	files          map[string]map[string][]byte
	failAssertion  atomic.Bool
	failFirefox    atomic.Bool
	legacyChromium atomic.Bool
	legacyOrigin   atomic.Bool
	blockOrigin    atomic.Bool
}

func newMatrixGuest(t *testing.T) *matrixGuestFixture {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 320, 240))); err != nil {
		t.Fatal(err)
	}
	return &matrixGuestFixture{root: t.TempDir(), png: data.Bytes(), instances: map[string]runtime.Instance{}, files: map[string]map[string][]byte{}}
}

func (*matrixGuestFixture) Kind() string                      { return runtime.NativeKind }
func (*matrixGuestFixture) Fingerprint() string               { return "native-matrix-fixture" }
func (*matrixGuestFixture) VerifyScope(context.Context) error { return nil }

func (f *matrixGuestFixture) Create(_ context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	instance := runtime.Instance{ID: req.CreationKey, State: "running", CPUCount: req.CPUCount, MemoryMB: req.MemoryMB, EndAt: time.Now().Add(req.Timeout)}
	f.instances[req.CreationKey] = instance
	f.files[req.CreationKey] = map[string][]byte{}
	return instance, nil
}

func (f *matrixGuestFixture) FindCreation(ctx context.Context, key string) (runtime.Instance, error) {
	return f.Get(ctx, runtime.Ref{ID: key, CreationKey: key})
}

func (f *matrixGuestFixture) Get(_ context.Context, ref runtime.Ref) (runtime.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	instance, ok := f.instances[ref.ID]
	if !ok || ref.ID != ref.CreationKey {
		return runtime.Instance{}, &runtime.Error{Code: "INSTANCE_MISSING", Status: 404}
	}
	return instance, nil
}

func (f *matrixGuestFixture) Kill(_ context.Context, ref runtime.Ref) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	instance, ok := f.instances[ref.ID]
	if !ok || ref.ID != ref.CreationKey {
		return fmt.Errorf("unknown cleanup ref %s", ref.ID)
	}
	instance.State = "stopped"
	f.instances[ref.ID] = instance
	delete(f.files, ref.ID)
	return nil
}

func (f *matrixGuestFixture) Probe(ctx context.Context, ref runtime.Ref, marker string) (runtime.Readiness, error) {
	instance, err := f.Get(ctx, ref)
	return runtime.Readiness{GuestAgentReady: instance.State == "running", BuildVerified: marker == strings.Repeat("b", 64),
		GuestAgentVersion: "matrix-fixture", GuestAgentSHA256: strings.Repeat("e", 64)}, err
}

func (f *matrixGuestFixture) ImportWorkspace(ctx context.Context, ref runtime.Ref, spec guestarchive.Receipt, archive io.Reader) (guestarchive.Receipt, error) {
	instance, err := f.Get(ctx, ref)
	if err != nil || instance.State != "running" {
		return guestarchive.Receipt{}, fmt.Errorf("no live workspace VM: %v", err)
	}
	dir, err := os.MkdirTemp(f.root, "guest-")
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	defer root.Close()
	if err := guestarchive.Import(ctx, root, spec, archive, -1, -1); err != nil {
		return guestarchive.Receipt{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	entries, err := fs.ReadDir(root.FS(), "suite")
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	for _, entry := range entries {
		path := filepath.Join("suite", entry.Name())
		data, err := root.ReadFile(path)
		if err != nil {
			return guestarchive.Receipt{}, err
		}
		f.files[ref.ID][path] = data
	}
	return spec, nil
}

func (f *matrixGuestFixture) Exec(ctx context.Context, ref runtime.Ref, cmd runtime.Command) (runtime.Exit, error) {
	instance, err := f.Get(ctx, ref)
	if err != nil || instance.State != "running" {
		return runtime.Exit{}, fmt.Errorf("no live Guest for fixture command: %v", err)
	}
	if cmd.Executable == "/usr/bin/uname" && len(cmd.Args) == 1 {
		if cmd.Args[0] == "-m" {
			return runtime.Exit{Stdout: "x86_64"}, nil
		}
		if cmd.Args[0] == "-r" {
			return runtime.Exit{Stdout: "6.1.155"}, nil
		}
	}
	if cmd.Executable == "/usr/bin/sha256sum" && len(cmd.Args) == 1 {
		f.mu.Lock()
		defer f.mu.Unlock()
		data, exists := f.files[ref.ID][strings.TrimPrefix(cmd.Args[0], "/workspace/")]
		if !exists {
			return runtime.Exit{Code: 1}, nil
		}
		return runtime.Exit{Stdout: fmt.Sprintf("%x  %s\n", sha256.Sum256(data), cmd.Args[0])}, nil
	}
	if cmd.Executable != "/usr/bin/node" || len(cmd.Args) == 0 {
		return runtime.Exit{Code: 127}, nil
	}
	versions := map[string]string{"chromium": matrixBrowsers[0].version, "firefox": matrixBrowsers[1].version, "webkit": matrixBrowsers[2].version}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch cmd.Args[0] {
	case "--version":
		return runtime.Exit{Stdout: "v24.18.0"}, nil
	case "/opt/runisle-browser/fixture.cjs":
		engine, tag := cmd.Args[1], cmd.Args[2]
		f.files[ref.ID]["proof-"+tag+".png"] = f.png
		framework := "1.62.0"
		if engine == "chromium" && f.legacyChromium.Load() {
			framework = "1.61.0"
		}
		data, err := json.Marshal(runtime.NativeBrowserProof{Engine: engine, Version: versions[engine], Framework: framework,
			OS: "linux", Arch: "x64", Result: "passed", UID: 1000, Loopback: true})
		return runtime.Exit{Stdout: string(data)}, err
	case "/opt/runisle-browser/run.cjs":
		if cmd.Args[1] == "--origin-capabilities" {
			if f.legacyOrigin.Load() {
				return runtime.Exit{Code: 2}, nil
			}
			return runtime.Exit{Stdout: "runisle-native-origin/1"}, nil
		}
		if cmd.Args[1] == "--artifact-capabilities" {
			return runtime.Exit{Stdout: "runisle-native-artifacts/1"}, nil
		}
		data, err := base64.RawURLEncoding.DecodeString(cmd.Args[1])
		if err != nil {
			return runtime.Exit{}, err
		}
		var request map[string]json.RawMessage
		if err := json.Unmarshal(data, &request); err != nil {
			return runtime.Exit{}, err
		}
		input := map[string]string{}
		for field, value := range request {
			var text string
			if json.Unmarshal(value, &text) == nil {
				input[field] = text
			}
		}
		files := f.files[ref.ID]
		app, suite := files[strings.TrimPrefix(input["app"], "/workspace/")], files[strings.TrimPrefix(input["suite"], "/workspace/")]
		if fmt.Sprintf("%x", sha256.Sum256(app)) != input["app_sha256"] || fmt.Sprintf("%x", sha256.Sum256(suite)) != input["suite_sha256"] ||
			input["version"] != versions[input["engine"]] {
			return runtime.Exit{Code: 2}, fmt.Errorf("fixture command did not pin the observed browser and materialized inputs")
		}
		if f.blockOrigin.Swap(false) {
			return runtime.Exit{Code: 3}, nil
		}
		passed := string(suite) == matrixPass && !f.failAssertion.Swap(false)
		if input["engine"] == "firefox" && f.failFirefox.Swap(false) {
			passed = false
		}
		result := map[string]any{"engine": input["engine"], "version": input["version"], "framework": input["framework"],
			"tag": input["tag"], "kernel": "6.1.155", "arch": "x64", "uid": 1000, "origin": input["origin"], "app_sha256": input["app_sha256"],
			"suite_sha256": input["suite_sha256"], "passed": passed, "screenshot_sha256": fmt.Sprintf("%x", sha256.Sum256(f.png))}
		if request["artifact_capture"] != nil && !passed {
			log := []byte("[log] \"Browser fixture <button>Saved</button>\"\n")
			trace, err := fixtureBrowserTrace(input["engine"], input["framework"])
			if err != nil {
				return runtime.Exit{}, err
			}
			files["suite-"+input["tag"]+".stdout.txt"] = log
			files["suite-"+input["tag"]+".trace.zip"] = trace
			result["captured_artifacts"] = []map[string]any{
				{"kind": "stdout", "size_bytes": len(log), "sha256": fmt.Sprintf("%x", sha256.Sum256(log))},
				{"kind": "trace", "size_bytes": len(trace), "sha256": fmt.Sprintf("%x", sha256.Sum256(trace))},
			}
		}
		output, err := json.Marshal(result)
		if err != nil {
			return runtime.Exit{}, err
		}
		files["suite-"+input["tag"]+".json"], files["suite-"+input["tag"]+".png"] = output, f.png
		if !passed {
			return runtime.Exit{Code: 1}, nil
		}
		return runtime.Exit{}, nil
	}
	return runtime.Exit{Code: 127}, nil
}

func fixtureBrowserTrace(engine, framework string) ([]byte, error) {
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	files := []struct{ name, data string }{
		{"trace.trace", fmt.Sprintf(`{"type":"context-options","version":8,"browserName":%q,"playwrightVersion":%q,"options":{"storageState":{"cookies":[{"name":"session","value":"fixture-sensitive-cookie"}]}},"monotonicTime":1}
{"type":"before","callId":"call@prior","startTime":2,"method":"click","params":{"value":"fixture-sensitive-action"}}
{"type":"after","callId":"call@prior","endTime":3,"result":{"body":"fixture-sensitive-result"}}
`, engine, framework)},
		{"trace.network", `{"type":"resource-snapshot","snapshot":{"request":{"headers":[{"name":"Authorization","value":"fixture-sensitive-authorization"},{"name":"X-Session","value":"fixture-sensitive-private-header"}],"url":"http://127.0.0.1/?fixture-sensitive-url"},"response":{"headers":[{"name":"Set-Cookie","value":"fixture-sensitive-cookie"}]}}}`},
		{"resources/0123456789abcdef0123456789abcdef01234567.json", `{"payload":{"secret":"fixture-sensitive-resource"}}`},
	}
	for _, file := range files {
		member, err := archive.Create(file.name)
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(member, file.data); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func (f *matrixGuestFixture) ReadFile(_ context.Context, ref runtime.Ref, path string, offset, limit int) (runtime.GuestFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[ref.ID][path]
	if !ok || ref.ID != ref.CreationKey || offset != 0 || len(data) > limit {
		return runtime.GuestFile{}, fmt.Errorf("unavailable fixture Guest file %s", path)
	}
	return runtime.GuestFile{Path: path, Content: data, Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}, nil
}

func (f *matrixGuestFixture) WriteFile(context.Context, runtime.Ref, string, string, *string, []byte) (runtime.GuestFile, error) {
	return runtime.GuestFile{}, fmt.Errorf("fixture must execute within the pinned Guest workspace")
}
