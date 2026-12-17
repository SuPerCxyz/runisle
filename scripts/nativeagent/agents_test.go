//go:build linux && amd64

package nativeagent_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"runisle/internal/connector"
	"runisle/internal/platform"
)

type source struct{ project, revision, session, head string }

func (c *client) seed() source {
	c.Helper()
	src := c.TempDir()
	git := func(args ...string) string {
		c.Helper()
		cmd := exec.CommandContext(c.ctx, "/usr/bin/git", append([]string{"-C", src, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false"}, args...)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + src, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file"}
		out, err := cmd.Output()
		if err != nil {
			c.Fatalf("local fixture %s: %v", args[0], err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--object-format=sha1", "--initial-branch=main", "--template=")
	for name, body := range map[string]string{"same.txt": "baseline\n", "go.mod": "module example.invalid/agents\n\ngo 1.24.0\n"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0644); err != nil {
			c.Fatal(err)
		}
	}
	git("add", "--", "same.txt", "go.mod")
	git("commit", "-m", "isolated test fixture")
	head := git("rev-parse", "HEAD")
	archive := filepath.Join(c.TempDir(), "archive")
	if err := connector.ArchiveGit(c.ctx, src, archive, connector.Policy{}); err != nil {
		c.Fatal(err)
	}
	project := c.send("POST", "/projects", row{"name": "Private agents", "project_kind": "git"}, 201)["project_id"].(string)
	upload, err := connector.NewClient(c.server.URL, c.token)
	if err != nil {
		c.Fatal(err)
	}
	staged, err := upload.StageGitArchive(c.ctx, connector.GitUpload{ProjectID: project, ConnectorID: "synthetic", RepositoryRef: "isolated", ArchiveDir: archive, MountPath: "."})
	if err != nil {
		c.Fatal(err)
	}
	published, err := upload.ImportGitArchive(c.ctx, staged)
	if err != nil || published.SourceImport == nil {
		c.Fatalf("Git import failed: %v", err)
	}
	revision := published.SourceImport.RevisionID
	session := c.send("POST", "/sessions/open", row{"explicit_project_id": project, "resume_mode": "new_from_saved_revision", "requested_vcpu": 1, "requested_memory_mb": memory, "baseline": row{"project_revision_manifest_id": revision}}, 200)
	if session["sandbox_id"] != nil || session["stage"] != "needs_revalidation" {
		c.Fatal("unverified image was not blocked before probing")
	}
	return source{project, revision, session["session_id"].(string), head}
}
func (c *client) probe(project string) {
	c.Helper()
	seed := c.send("POST", "/sandboxes", row{"project_id": project, "template_id": template, "vcpu": 1, "memory_mb": memory}, 202)
	c.wait(seed)
	box := "/sandboxes/" + seed["resource_id"].(string)
	c.wait(c.send("POST", box+"/image-probe", row{}, 202))
	c.wait(c.send("DELETE", box, row{}, 202))
	c.capacity(0)
	current := c.get("/image-catalog/" + template)["revisions"].([]any)[0].(row)
	installed := map[string]string{}
	for _, raw := range current["measured_tools"].([]any) {
		tool := raw.(row)
		if tool["name"] == "go" {
			installed[tool["version"].(string)] = tool["executable_path"].(string)
		}
	}
	if current["verification_state"] != "verified" || len(installed) != 2 || installed["1.24.0"] != "/usr/local/go/bin/go" || installed["1.25.0"] != "/usr/bin/go" {
		c.Fatalf("image probe did not verify both Go installations: %v", installed)
	}
}

type agent struct {
	version, executable, root, path              string
	task, run, workspace, plan, sandbox, storage string
	execution                                    row
	begin, end                                   int64
}

func (c *client) launch(src source, a *agent) {
	c.Helper()
	profile := c.send("POST", "/environment-profiles", row{
		"name": "Go " + a.version, "spec": row{"selection": row{"mode": "pinned_template", "template_revision_id": template},
			"runtime_instance_ids": []string{instance}, "platform": row{"os": "linux", "architecture": "amd64"},
			"tool_requirements":     []row{{"name": "go", "version_constraint": a.version, "required": true, "purpose": "compiler"}},
			"required_capabilities": []string{"process_exec"}, "secret_refs": []string{},
			"resource_limits": row{"vcpu": 1, "memory_mb": memory}, "working_directory": ".", "package_install_policy": "allow_declared", "fallback_policy": "none"}}, 201)
	task := c.tool("agent_task_create", row{"session_id": src.session, "project_id": src.project, "goal": "Check private Git with Go " + a.version, "base_revision": src.revision, "idempotency_key": "task-" + a.version, "environment_request": row{"mode": "profile", "profile_id": profile["profile_id"]}}, "ok")
	a.task = task["task_id"].(string)
	a.run = task["agent_run_ids"].([]any)[0].(string)
	a.workspace = task["workspace_ids"].([]any)[0].(string)
	plans := task["environment_plan_ids"].([]any)
	if len(plans) != 1 {
		c.Fatalf("Go %s: no unique plan, task state %v", a.version, task["state"])
	}
	a.plan = plans[0].(string)
	plan := c.tool("environment_plan_get", row{"plan_id": a.plan}, "ok")
	tools := plan["selected_tools"].([]any)
	if len(tools) != 1 || tools[0].(row)["executable_path"] != a.executable || tools[0].(row)["version"] != a.version || plan["template_revision_id"] != template || plan["artifact"].(row)["rootfs_digest"] != c.digest {
		c.Fatal("plan changed tool or source image")
	}
	launch := c.tool("sandbox_create", row{"project_id": src.project, "plan_id": a.plan, "workspace_ids": []string{a.workspace}, "idempotency_key": "launch-" + a.version}, "accepted")
	c.wait(launch)
	a.sandbox = "/sandboxes/" + launch["resource_id"].(string)
	ready := c.get(a.sandbox + "/readiness")
	if ready["workspace_ready"] != true || ready["build_verified"] != true || ready["tools_ready"] != true || ready["guest_agent_ready"] != true || c.get(a.sandbox + "/network")["mode"] != "disabled" {
		c.Fatal("isolated Guest not ready")
	}
	outside := *c
	outside.token = c.outsider
	outside.send("GET", a.sandbox+"/files?path=same.txt", nil, 404)
	outside.send("GET", "/workspaces/"+a.workspace, nil, 404)
}
func (c *client) checkLease(src source, a *agent) {
	c.Helper()
	workspace := "/workspaces/" + a.workspace
	view := c.get(workspace + "/status")
	expires, err := time.Parse(time.RFC3339Nano, fmt.Sprint(view["writer_lease_expires_at"]))
	if err != nil || !expires.After(time.Now()) || view["writer_lease_owner"] != c.user || view["fencing_epoch"].(float64) < 1 || view["base_revision"] != src.revision || view["project_id"] != src.project {
		c.Fatal("missing independent writer lease")
	}
	status := c.get(workspace + "/storage")
	if status["attachment_state"] != "materialized" || status["attached_sandbox_id"] != strings.TrimPrefix(a.sandbox, "/sandboxes/") || status["runtime_instance_id"] != instance || status["available"] != true {
		c.Fatal("workspace is not attached to the selected Guest")
	}
	a.storage = status["storage_ref"].(string)
	c.Logf("go=%s task=%s run=%s workspace=%s epoch=%.0f attachment=materialized", a.version, a.task, a.run, a.workspace, view["fencing_epoch"])
}

// 常量脚本只在本轮导入的临时 Git 夹具中操作。两端同时改同一文件，
// 并分别在 Git 暂存区与工作树写入不同内容。所有路径都由测试固定。
const exercise = `
set -eu
test -d .git && test ! -L .git
test "$(git rev-parse --absolute-git-dir)" = /workspace/.git
test "$(git symbolic-ref HEAD)" = refs/heads/main
test "$(git show :same.txt)" = baseline
test "$(/bin/busybox cat same.txt)" = baseline
test "$(/bin/busybox id -u)" = 1000
test "$GOTOOLCHAIN" = local
globals() { /bin/busybox sha256sum /etc/profile /etc/gitconfig /usr/bin/go /usr/local/go/bin/go; }
before="$(globals)"
ver="$(go env GOVERSION)"
check() {
  test "$(git symbolic-ref HEAD)" = "refs/heads/agent-$ver"
  test "$(git show :same.txt)" = "staged-$ver"
  test "$(/bin/busybox cat same.txt)" = "dirty-$ver"
  test "$(git status --short -- same.txt)" = "MM same.txt"
}
git branch -m "agent-$ver"
printf 'staged-%s\n' "$ver" > same.txt
git add -- same.txt
printf 'dirty-%s\n' "$ver" > same.txt
check
/bin/busybox date +%s
go version
printf '%s\n' "$PATH" "$GOTOOLCHAIN"
command -v go
go env GOROOT
git rev-parse HEAD
/bin/busybox sleep 8
check
test "$(globals)" = "$before"
printf '%s\n' "$before"
/bin/busybox date +%s
`

func (c *client) execute(a *agent, other string) {
	c.Helper()
	bad := c.send("POST", a.sandbox+"/exec", platform.GuestAction{Executable: other, Args: []string{"version"}, WorkingDir: "/workspace", TimeoutSeconds: 5}, 409)
	if bad["code"] != "GUEST_TOOL_MISMATCH" {
		c.Fatal("the conflicting tool was not refused")
	}
	a.execution = c.send("POST", a.sandbox+"/exec", platform.GuestAction{
		Executable: "/bin/busybox", Args: []string{"sh", "-ec", exercise}, WorkingDir: "/workspace", TimeoutSeconds: 35,
		Environment: map[string]string{"GOTOOLCHAIN": "auto", "GOROOT": "/ignored", "GOPROXY": "off", "GOSUMDB": "off", "XDG_CONFIG_HOME": "/tmp", "XDG_CACHE_HOME": "/tmp"}}, 202)
}

func (c *client) result(src source, a *agent) string {
	c.Helper()
	c.wait(a.execution)
	run := c.get("/executions/" + a.execution["resource_id"].(string))
	if run["exit_code"] != float64(0) {
		c.Fatalf("Go %s fixture exited %v", a.version, run["exit_code"])
	}
	lines := strings.Split(strings.TrimSpace(run["stdout"].(string)), "\n")
	if len(lines) != 12 || lines[1] != "go version go"+a.version+" linux/amd64" || lines[2] != a.path || lines[3] != "local" || lines[4] != a.executable || lines[5] != a.root || lines[6] != src.head {
		c.Fatalf("Go %s actual PATH, version, root or Git baseline mismatch (%d fields)", a.version, len(lines))
	}
	var err error
	a.begin, err = strconv.ParseInt(lines[0], 10, 64)
	if err != nil {
		c.Fatal(err)
	}
	a.end, err = strconv.ParseInt(lines[11], 10, 64)
	if err != nil || a.end <= a.begin {
		c.Fatal("invalid process times")
	}
	return strings.Join(lines[7:11], "\n")
}

// 从同一控制面依次读 A、B、A，避免仅凭不同 Guest 的时钟推测并发。
func (c *client) overlap(a, b *agent) {
	c.Helper()
	deadline := time.After(12 * time.Second)
	running := func(a *agent) bool {
		row := c.get("/executions/" + a.execution["resource_id"].(string))
		return row["operation_id"] == a.execution["operation_id"] && row["state"] == "running"
	}
	for !running(a) || !running(b) || !running(a) {
		select {
		case <-deadline:
			c.Fatal("did not observe both live executions on one control plane")
		case <-time.After(100 * time.Millisecond):
		}
	}
	c.Log("observed both executions running on one control plane")
}

func (c *client) receipts(src source, a *agent, checkpoint, dirty string, save row) {
	c.Helper()
	diff := c.get("/workspaces/" + a.workspace + "/diff")
	changed := diff["changed_files"].([]any)
	matches := 0
	for _, raw := range changed {
		file := raw.(row)
		if file["path"] == "same.txt" && file["sha256"] == dirty {
			matches++
		}
	}
	if diff["base_revision"] != src.revision || diff["truncated"] != false || len(diff["deleted_files"].([]any)) != 0 || matches != 1 {
		c.Fatal("wrong workspace diff")
	}
	task := c.tool("agent_task_get", row{"task_id": a.task}, "ok")
	summary := "Go " + a.version + " verified on a private Git worktree. SHA-256 " + dirty
	c.send("POST", "/agent-runs/"+a.run+"/finish", platform.AgentRunFinish{State: "succeeded", Summary: summary, Checkpoint: checkpoint}, 200, int(task["version"].(float64)))
	task = c.tool("agent_task_get", row{"task_id": a.task}, "ok")
	run := c.tool("agent_run_get", row{"agent_run_id": a.run}, "ok")
	if task["state"] != "succeeded" || run["state"] != "succeeded" || run["result_summary"] != summary || task["project_id"] != src.project || task["session_id"] != src.session || !slices.Contains(task["checkpoint_ids"].([]any), any(checkpoint)) || run["task_id"] != a.task || run["workspace_id"] != a.workspace || run["checkpoint_id"] != checkpoint {
		c.Fatal("task/run checkpoint association missing")
	}
	audited := map[any]bool{}
	for _, item := range c.get("/audit-logs?limit=100")["items"].([]any) {
		e := item.(row)
		if e["action"] == "operation.finished" && e["actor_id"] == c.user && e["outcome"] == "succeeded" {
			audited[e["resource_id"]] = true
		}
	}
	for _, id := range []any{a.execution["operation_id"], save["operation_id"]} {
		if !audited[id] || !slices.Contains(run["operation_ids"].([]any), id) {
			c.Fatal("missing operation audit or AgentRun receipt")
		}
	}
	c.Logf("task=%s run=%s state=%v private_diff_and_audit=verified", a.task, a.run, run["state"])
}

func (c *client) save(src source, a *agent) string {
	c.Helper()
	path := "/workspaces/" + a.workspace
	view := c.get(path)
	dirty := fmt.Sprintf("%x", sha256.Sum256([]byte("dirty-go"+a.version+"\n")))
	if c.get(a.sandbox + "/files?path=same.txt")["sha256"] != dirty {
		c.Fatal("dirty bytes not isolated")
	}
	save := c.tool("workspace_checkpoint", row{"workspace_id": a.workspace, "expected_version": view["version"], "target_durability": "host_local", "idempotency_key": "save-" + a.version}, "accepted")
	c.wait(save)
	c.wait(c.send("DELETE", a.sandbox, row{}, 202))
	stopped := c.get(path + "/status")
	heads := stopped["git_repositories"].([]any)
	if stopped["writer_lease_owner"] != nil || len(heads) != 1 || heads[0].(row)["branch_ref"] != "refs/heads/agent-go"+a.version || heads[0].(row)["head_oid"] != src.head || stopped["checkpoint_generation"] != stopped["current_generation"] || stopped["current_generation"].(float64) < 1 {
		c.Fatal("private branch, head, generation or lease release mismatch")
	}
	checkpoint := stopped["last_checkpoint_id"].(string)
	c.receipts(src, a, checkpoint, dirty, save)
	recovered := c.get(path + "/storage?checkpoint_id=" + checkpoint)
	if recovered["attachment_state"] != "detached" || recovered["recovery_state"] != "verified" || recovered["verified_bytes"].(float64) <= 0 {
		c.Fatal("checkpoint failed offline verification")
	}
	for _, item := range c.get(path + "/files")["files"].([]any) {
		file := item.(row)
		if file["path"] == "same.txt" && file["sha256"] == dirty {
			c.Logf("Go %s workspace=%s checkpoint=%s branch=agent-go%s saved_sha256=%s lease=released", a.version, a.workspace, checkpoint, a.version, dirty)
			return checkpoint
		}
	}
	c.Fatal("checkpoint lost the isolated working-tree change")
	return ""
}

// GIT-025 / PE-028. No browser fixture, SSH, external Git or production database.
func TestNativeAgentGitKVM(t *testing.T) {
	c := start(t)
	c.capacity(0)
	src := c.seed()
	c.probe(src.project)
	a := agent{version: "1.24.0", executable: "/usr/local/go/bin/go", root: "/usr/local/go", path: "/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin"}
	b := agent{version: "1.25.0", executable: "/usr/bin/go", root: "/opt/go-1.25.0", path: "/usr/bin:/usr/local/bin:/bin"}
	c.launch(src, &a)
	c.launch(src, &b)
	c.capacity(2)
	c.checkLease(src, &a)
	c.checkLease(src, &b)
	if a.task == b.task || a.run == b.run || a.workspace == b.workspace || a.plan == b.plan || a.sandbox == b.sandbox || a.storage == b.storage {
		t.Fatal("agents share a private writable resource")
	}
	// 两项租约均有效时，让宿主机从 Jailer 与 VMM 描述符独立确认实际磁盘。
	if err := os.WriteFile(filepath.Join(os.TempDir(), "observe"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	observed := filepath.Join(filepath.Dir(os.TempDir()), "observed")
	deadline := time.After(20 * time.Second)
	for {
		if _, err := os.Stat(observed); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("no host isolation evidence")
		case <-time.After(100 * time.Millisecond):
		}
	}
	c.execute(&a, b.executable)
	c.execute(&b, a.executable)
	c.overlap(&a, &b)
	left, right := c.result(src, &a), c.result(src, &b)
	overlap := min(a.end, b.end) - max(a.begin, b.begin)
	if overlap <= 0 || left != right {
		t.Fatal("no process overlap or different global configuration")
	}
	t.Logf("source=%s revision=%s head=%s rootfs=%s overlap=%ds globals_sha256=%x", src.project, src.revision, src.head, c.digest, overlap, sha256.Sum256([]byte(left)))
	first := c.save(src, &a)
	c.capacity(1)
	c.checkLease(src, &b)
	second := c.save(src, &b)
	if first == second {
		t.Fatal("agents share checkpoint IDs")
	}
	c.capacity(0)
	t.Log("two distinct active writer leases, verified Git checkpoints, no remaining guests or reservations")
}
