//go:build linux && amd64

package nativesnapshot_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"runisle/internal/platform"
)

// Resolve the kernel-assigned loopback port from the actual child process.
// A guessed port might belong to an unrelated service.
func loopback(pid int) string {
	root := filepath.Join("/proc", strconv.Itoa(pid))
	sockets := map[string]bool{}
	fds, _ := os.ReadDir(filepath.Join(root, "fd"))
	for _, fd := range fds {
		name, _ := os.Readlink(filepath.Join(root, "fd", fd.Name()))
		if strings.HasPrefix(name, "socket:[") {
			sockets[name] = true
		}
	}
	table, _ := os.ReadFile(filepath.Join(root, "net", "tcp"))
	for _, line := range strings.Split(string(table), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 9 && fields[3] == "0A" && strings.HasPrefix(fields[1], "0100007F:") && sockets["socket:["+fields[9]+"]"] {
			if port, err := strconv.ParseUint(fields[1][9:], 16, 16); err == nil && port != 0 {
				return "http://127.0.0.1:" + strconv.Itoa(int(port))
			}
		}
	}
	return ""
}

func splitControl(t *testing.T, ctx context.Context) {
	t.Helper()
	type row = map[string]any
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if !regexp.MustCompile(`^postgres://runisle_agent:[0-9a-f]{48}@127\.0\.0\.1:[0-9]{1,5}/runisle_agent\?sslmode=disable$`).MatchString(dsn) {
		t.Fatal("private database fixture required")
	}
	folder := t.TempDir()
	credential := filepath.Join(folder, "dsn")
	if err := os.WriteFile(credential, []byte(dsn), 0600); err != nil {
		t.Fatal("could not create ephemeral private database configuration")
	}
	tenant := platform.NewID("tenant")
	cmd := func(args ...string) *exec.Cmd {
		proc := exec.CommandContext(ctx, filepath.Join(filepath.Dir(os.TempDir()), "runisle"), args...)
		proc.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + folder, "TMPDIR=" + folder,
			"RUNISLE_DATABASE_URL_FILE=" + credential, "RUNISLE_OBJECT_DIR=" + filepath.Join(folder, "objects"),
			"RUNISLE_LISTEN=127.0.0.1:0", "RUNISLE_EXTERNAL_WORKER=1",
			"RUNISLE_NATIVE_TENANT=" + tenant, "RUNISLE_NATIVE_INSTANCE=power-host", "RUNISLE_NATIVE_TEMPLATE_REVISION=power-image",
			"RUNISLE_NATIVE_SOCKET=" + os.Getenv("RUNISLE_NATIVE_SOCKET"), "RUNISLE_NATIVE_GUEST_AGENT_SHA256=" + os.Getenv("RUNISLE_NATIVE_GUEST_AGENT_SHA256")}
		proc.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		return proc
	}
	admin, err := cmd("init-admin", tenant, "Independent workers", "Fixture").Output()
	var identity struct {
		Token string `json:"token"`
	}
	if err != nil || json.Unmarshal(admin, &identity) != nil || identity.Token == "" {
		t.Fatal("init-admin failed")
	}
	clear(admin)
	start := func(mode string) (int, func()) {
		t.Helper()
		proc := cmd(mode)
		if err := proc.Start(); err != nil {
			t.Fatal("start failed", mode)
		}
		done := make(chan error, 1)
		go func() { done <- proc.Wait() }()
		return proc.Process.Pid, func() {
			_ = proc.Process.Signal(syscall.SIGTERM)
			select {
			case err := <-done:
				if err != nil {
					t.Error("unexpected process exit", mode)
				}
			case <-time.After(10 * time.Second):
				_ = proc.Process.Kill()
				<-done
				t.Error("shutdown deadline", mode)
			}
		}
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var origin string
	var pid int
	serve := func() func() {
		t.Helper()
		var close func()
		pid, close = start("serve")
		until := time.Now().Add(20 * time.Second)
		for time.Now().Before(until) {
			origin = loopback(pid)
			if origin != "" {
				resp, err := client.Get(origin + "/readyz")
				if err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == 204 {
						return close
					}
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		close()
		t.Fatal("serve not ready")
		return nil
	}
	send := func(method, path string, body any, status int) row {
		t.Helper()
		if origin == "" || loopback(pid) != origin {
			t.Fatal("expected own loopback listener")
		}
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, origin+"/api/v1"+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal("invalid fixture request")
		}
		req.Header.Set("Authorization", "Bearer "+identity.Token)
		if method != "GET" {
			req.Header.Set("Idempotency-Key", platform.NewID("request"))
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("no API response")
		}
		defer resp.Body.Close()
		var got row
		if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&got) != nil || resp.StatusCode != status {
			t.Fatalf("%s %s failed HTTP=%d code=%v", method, path, resp.StatusCode, got["code"])
		}
		return got
	}
	get := func(path string) row { t.Helper(); return send("GET", path, nil, 200) }
	state := func(op row) any { return get("/operations/" + op["operation_id"].(string))["state"] }
	wait := func(op row) {
		t.Helper()
		for {
			switch state(op) {
			case "succeeded":
				return
			case "failed", "cancelled":
				current := get("/operations/" + op["operation_id"].(string))
				t.Fatalf("worker operation failed kind=%v code=%v", current["kind"], current["error_code"])
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(150 * time.Millisecond):
			}
		}
	}
	stopAPI := serve()
	defer func() {
		if stopAPI != nil {
			stopAPI()
		}
	}()
	project := send("POST", "/projects", row{"name": "Independent worker"}, 201)
	op := send("POST", "/sandboxes", row{"project_id": project["project_id"], "template_id": "power-image", "vcpu": 1, "memory_mb": 256}, 202)
	for range 4 {
		if state(op) != "pending" {
			t.Fatal("API dispatched work before worker startup")
		}
		time.Sleep(250 * time.Millisecond)
	}
	workerPID, stopWorker := start("worker")
	defer stopWorker()
	if pid == workerPID {
		t.Fatal("expected dedicated worker")
	}
	wait(op)
	box := "/sandboxes/" + op["resource_id"].(string)
	ready := get(box + "/readiness")
	if ready["guest_agent_ready"] != true || ready["build_verified"] != true || get(box + "/network")["mode"] != "disabled" {
		t.Fatal("unverified worker guest")
	}
	action := platform.GuestAction{Executable: "/bin/busybox", Args: []string{"sh", "-ec", "printf 'standalone' > standalone.txt"}, WorkingDir: "/workspace", TimeoutSeconds: 5}
	executed := send("POST", box+"/exec", action, 202)
	wait(executed)
	if get("/executions/" + executed["resource_id"].(string))["exit_code"] != float64(0) {
		t.Fatal("Guest write failed")
	}
	stopAPI()
	transport.CloseIdleConnections()
	stopAPI = nil
	stopAPI = serve()
	if get(box + "/files?path=standalone.txt")["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("standalone"))) || state(op) != "succeeded" {
		t.Fatal("API restart lost Guest bytes or operation receipt")
	}
	for _, step := range []struct {
		name, target string
		body         row
	}{
		{"pause", "PAUSED", row{}}, {"resume", "RUNNING", row{"mode": "resident"}}, {"hibernate", "HIBERNATED", row{}}, {"unhibernate", "RUNNING", row{}},
	} {
		wait(send("POST", box+"/"+step.name, step.body, 202))
		if get(box)["state"] != step.target {
			t.Fatalf("unexpected post-%s state", step.name)
		}
		if step.name == "hibernate" {
			items := get(box + "/snapshots")["items"].([]any)
			if len(items) != 1 || items[0].(row)["state"] != "ready" || items[0].(row)["size_bytes"].(float64) < 256<<20 {
				t.Fatal("missing restorable snapshot")
			}
			// 服务端重测实际空闲资源后再尝试恢复，禁止放宽调度限制。
			host := send("POST", "/hosts/power-host/probe", row{}, 200)
			if host["capacity"].(row)["active_guests"] != float64(0) {
				t.Fatal("hibernation left an active guest")
			}
		}
	}
	restored := get(box + "/readiness")
	if ready["incarnation_id"] == restored["incarnation_id"] || restored["guest_agent_ready"] != true || restored["build_verified"] != true || get(box + "/files?path=standalone.txt")["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("standalone"))) {
		t.Fatal("restore lost guest bytes or reused old identity")
	}
	t.Log("REST pause/resume and hibernate/unhibernate verified with a new Guest incarnation")
	wait(send("DELETE", box, row{}, 202))
	status := send("POST", "/hosts/power-host/probe", row{}, 200)
	if status["reserved_guests"] != float64(0) || status["capacity"].(row)["active_guests"] != float64(0) {
		t.Fatal("standalone guest not reclaimed")
	}
	t.Log("standalone serve pending, independent worker dispatched, Guest bytes and operation persisted across API restart, reservations=0")
}
