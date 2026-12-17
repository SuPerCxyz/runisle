"""Collect MCP tool observations from passed tests, without persisting request data."""
import collections
import hashlib
import itertools
import json
import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parents[1]
DIGEST = "bfa5ad2c970aa53d7a0eb082a8dc711b2130bd08d5d76c512a298b8ef536ac52"
ROLES = ("admin", "viewer")
MODES = {"http": "H", "stdio": "S"}
VERSIONS = {"2026-07-28": "26", "2025-11-25": "25"}
GUARDS = {"INVALID_ARGUMENT": "I", "FORBIDDEN": "F", "UNSUPPORTED_CAPABILITY": "U"}
OUTCOMES = set(GUARDS) | {
    "ok", "accepted", "needs_sync", "needs_selection", "unavailable", "NOT_FOUND",
    "MERGE_CONFLICT", "IDEMPOTENCY_CONFLICT", "WORKSPACE_BUSY", "STALE_VERSION",
}
WIRE = "TestPostgresMCPContractMatrix"
PTY = "TestNativePTYKVM"
BROWSERS = "TestNativeMatrixKVM"
MARK = re.compile(r"^\s*\w+_test\.go:\d+: MCP_EVIDENCE (\w+) (\w+) ([0-9-]+) (\w+)\s*$")
SUITES = {
    "TestPostgresAgentTaskIsolationAndCancellation",
    "TestPostgresConnectorRemoteChoice",
    "TestPostgresDebugRESTMCP",
    "TestPostgresEnvironmentDirectoryExecutionAndRevocation",
    "TestPostgresEnvironmentHistoryRanksVerifiedBuilds",
    "TestPostgresGitConnectorSourceRoundTrip",
    "TestPostgresGuestCheckpointPersistsAndFences",
    "TestPostgresGuestTransfer",
    "TestPostgresImageBuildRESTMCP",
    "TestPostgresKnowledgePrivateHistory",
    "TestPostgresMCPAuthorization",
    "TestPostgresMCPContractMatrix",
    "TestPostgresMCPSharedOperations",
    "TestPostgresMCPTransports",
    "TestPostgresMCPWorkspacePrepareRestoreExport",
    "TestPostgresNativeCatalogRouting",
    "TestPostgresNativeMatrixProduct",
    "TestPostgresNativeVolumes",
    "TestPostgresNonGitTestMatrix",
    "TestPostgresPreviewAuthorization",
    "TestPostgresProjectDeletion",
    "TestPostgresProjectIdentityBindProofs",
    "TestPostgresProjectKnowledgeRevisionsAndRevocation",
    "TestPostgresRepositoryPushTransports",
    "TestPostgresRepositorySecretsHTTPMCP",
    "TestPostgresRuntimeBudgetRESTAndMCPSharePolicy",
    "TestPostgresSandboxFork",
    "TestPostgresSandboxPower",
    "TestPostgresSandboxPowerRevocation",
    "TestPostgresScheduledDeletionRESTMCP",
    "TestPostgresSessionCheckpointRestoreAndArchivedBinding",
    "TestPostgresSessionOpenLaunchesAndContinuesWorkspace",
    "TestPostgresSessionRESTMCP",
    "TestPostgresSnapshotRESTMCP",
    "TestPostgresUnbindIdempotencyTargetsBinding",
    "TestPostgresWorkspaceCommit",
    "TestPostgresWorkspaceMergeCASAndConflicts",
    "TestPostgresWorkspaceStorageHTTP",
    "TestRegisteredToolCoverage",
}
CHILDREN = {
    f"{WIRE}/{version}/{mode}/{role}" for version, mode, role in itertools.product(VERSIONS, MODES, ROLES)
} | {f"TestPostgresMCPTransports/{version}/{mode}" for version, mode in itertools.product(VERSIONS, MODES)}
ALLOWED = SUITES | CHILDREN | {PTY, BROWSERS, BROWSERS + "/REST_and_MCP"}


def require(ok, reason):
    if not ok:
        raise SystemExit(reason)


def definitions():
    raw = (ROOT / "contracts/mcp-tools.json").read_bytes()
    require(hashlib.sha256(raw).hexdigest() == DIGEST, "Unexpected contract digest")
    tools = {tool["name"]: tool["x-microvm"]["required_scopes"] for tool in json.loads(raw)["tools"]}
    require(len(tools) == 132, "Missing contract entries")
    return tools


CONTRACT = definitions()


def validate(row):
    require(isinstance(row, (list, tuple)) and len(row) == 5 and all(isinstance(v, str) for v in row),
            "Invalid evidence row")
    tool, mode, version, category, case = row
    require(tool in CONTRACT and mode in MODES and version in VERSIONS and category in OUTCOMES
            and case in ALLOWED, "Invalid evidence fields")
    if case.startswith(WIRE + "/"):
        require(case.split("/")[1:3] == [version, mode] and category in GUARDS, "Invalid wire evidence")
    return tuple(row)


def capture_pg(lines):
    passed, records, failed = set(), [], False
    for line in lines:
        obj = json.loads(line)
        key = obj["Package"], obj.get("Test", "")
        if obj["Action"] == "pass":
            passed.add(key)
        elif obj["Action"] in {"fail", "skip"}:
            failed = True
            # Drain the stream so test processes and Docker cleanup can finish normally.
            print("Test did not pass:", key[1] if key[1] in ALLOWED else "package or subtest", file=sys.stderr)
        elif obj["Action"] == "output" and (match := MARK.fullmatch(obj.get("Output", ""))):
            records.append((key, validate((*match.groups(), key[1]))))
    require(not failed, "Incomplete PostgreSQL run")
    require(all(("runisle/internal/" + package, "") in passed for package in ("mcpapi", "platform", "httpapi")),
            "A package did not pass")
    require(SUITES | CHILDREN <= {test for _, test in passed}, "Missing passed cases")
    require(all(key in passed for key, _ in records), "Observed an incomplete test")
    rows = [row for _, row in records]
    verify_wire(rows)
    return rows


def capture_native(lines, parent):
    running, passed = "", set()
    complete = False
    rows = []
    for line in lines:
        line = line.strip()
        if line.startswith("=== RUN "):
            running = line.split()[-1]
        elif line.startswith("--- PASS: "):
            passed.add(line.split()[2])
        elif line == "PASS":
            complete = True
        elif line == "FAIL" or line.startswith(("--- FAIL:", "--- SKIP:")):
            raise SystemExit("Native product test did not pass")
        elif match := MARK.fullmatch(line):
            rows.append(validate((*match.groups(), running)))
    require(complete and parent in passed and rows and all(row[4] in passed and row[4].split("/")[0] == parent
            for row in rows), "Missing Native product test evidence")
    return rows


def verify_wire(rows):
    evidence = collections.defaultdict(dict)
    for tool, mode, version, outcome, case in rows:
        if case.startswith(WIRE + "/"):
            key = tool, case.split("/")[-1]
            require((mode, version) not in evidence[key], "Duplicate wire result")
            evidence[key][mode, version] = GUARDS[outcome]
    result = {}
    for key in itertools.product(CONTRACT, ROLES):
        cells = evidence[key]
        require(len(cells) == 4 and len(set(cells.values())) == 1, f"Inconsistent or missing wire result for {key}")
        result[key] = next(iter(cells.values()))
    return result


def emit(rows):
    for row in sorted(set(rows)):
        print(json.dumps(row, separators=(",", ":")))


# These notes describe explicit assertions in the named tests. Never attach a
# note unless a passing named test actually observed the corresponding tool.
ASSERTIONS = {
    "agent_task_cancel": ("AgentTaskIsolationAndCancellation", "取消完成，保留检查点"),
    "debug_session_stop": ("DebugRESTMCP", "过期会话回收，重复停止只清理一次"),
    "image_build_start": ("ImageBuildRESTMCP", "本批仅取消和失败，成功构建另见实机报告"),
    "operation_cancel": ("MCPSharedOperations", "已取消，目标项目保持活动"),
    "operation_get": ("MCPSharedOperations", "读回完成的归档操作"),
    "project_archive": ("MCPSharedOperations", "跨会话读回 archived，另测取消"),
    "project_delete": ("ProjectDeletion", "进入保留，另验撤权阻断和到期回收"),
    "repository_push": ("RepositoryPushTransports", "隔离 TLS 仓库核对分支，仅接收一次"),
    "sandbox_create": ("MCPSharedOperations", "启动完成，另验受理时来宾尚未就绪"),
    "sandbox_delete_file": (PTY, "删除完成，目录复查为空"),
    "sandbox_destroy": ("MCPSharedOperations", "回收完成，提供方无残留"),
    "sandbox_exec": ("MCPSharedOperations", "读回退出结果，与 REST 共用执行记录"),
    "sandbox_exec_start": ("MCPSharedOperations", "执行完成，提供方仅执行一次"),
    "sandbox_fork": ("SandboxFork", "独立冷克隆，核对子实例与回收"),
    "sandbox_hibernate": ("SnapshotRESTMCP", "休眠完成，保留快照"),
    "sandbox_kill": ("MCPSharedOperations", "终止完成，健康状态不再就绪"),
    "sandbox_operation_get": ("MCPSharedOperations", "受理与终态分别读回"),
    "sandbox_pause": (PTY, "已暂停"),
    "sandbox_process_kill": (PTY, "执行已取消，进程列表已清空"),
    "sandbox_pty_close": (PTY, "终端到达 EOF，清理来宾进程组"),
    "sandbox_reboot": ("SandboxPower", "重启完成，重验新运行实例"),
    "sandbox_resume": (PTY, "恢复运行，可读取原文件"),
    "sandbox_snapshot_create": (PTY, "快照入列表，恢复后原文件可读"),
    "sandbox_snapshot_restore": ("SnapshotRESTMCP", "新运行实例就绪，重复恢复共用操作"),
    "sandbox_start": ("SandboxPower", "启动完成"),
    "sandbox_stop": ("SandboxPower", "关机完成"),
    "sandbox_unhibernate": ("SnapshotRESTMCP", "唤醒完成"),
    "session_open": ("SessionOpenLaunchesAndContinuesWorkspace", "来宾就绪，下一会话继续工作区"),
    "volume_attach": ("NativeVolumes", "已挂接"),
    "volume_create": ("NativeVolumes", "卷已可用"),
    "volume_delete": ("NativeVolumes", "已删除"),
    "workspace_attach": ("SandboxPower", "已挂接并读回工作文件"),
    "workspace_checkpoint": ("GuestCheckpointPersistsAndFences", "已保存，内容与来宾一致"),
    "workspace_commit": ("WorkspaceCommit", "提交完成，核对导出 Git bundle"),
    "test_run_cancel": (BROWSERS, "创建中取消，等待终态与清理"),
    "test_run_start": (BROWSERS, "复跑保留断言失败与独立尝试记录"),
}


def short_case(case):
    return case.split("/")[0].removeprefix("TestPostgres")


def report(rows):
    wire = verify_wire(rows)
    require(len(set(rows)) == len(rows), "Supply one set of deduplicated events per run")
    business = [row for row in rows if not row[4].startswith(WIRE + "/")]
    successful = [row for row in business if row[3] in {"ok", "accepted"}]
    ok = {row[0] for row in successful if row[3] == "ok"}
    accepted = {row[0] for row in successful if row[3] == "accepted"}
    missing = set(CONTRACT) - (ok | accepted)
    require(not missing, "Not observed: " + ", ".join(sorted(missing)))
    require(accepted <= set(ASSERTIONS), "Unreviewed asynchronous result")
    for tool, (case, _) in ASSERTIONS.items():
        require(any(row[0] == tool and short_case(row[4]) == case for row in successful),
                "Missing assertion coverage for " + tool)
    print("# MCP 逐工具观测\n")
    print("来源与复现见 [MCP 验收](mcp-acceptance.md)。合同 SHA-256 为 " + chr(96) + DIGEST + chr(96) + "。\n")
    print(f"共 {len(CONTRACT)} 个工具。{len(ok)} 个收到过 ok，其中 {len(ok & accepted)} 个也收到过 accepted。"
          f"另有 {len(accepted - ok)} 个仅返回 accepted。未观测到有效业务回复的工具为 {len(missing)} 个。"
          f"标准拒绝矩阵包含 {len(wire) * len(MODES) * len(VERSIONS)} 次调用。去重后另有 {len(business)} 条业务场景事件。\n")
    for role in ROLES:
        counts = collections.Counter(code for (_, r), code in wire.items() if r == role)
        print(f"- {role} 在每一协议和传输组合下均有 {counts['I']} 个发现后拒绝非法参数、"
              f"{counts['F']} 个权限拒绝和 {counts['U']} 个当前能力不支持。")
    print("\nI 表示 INVALID_ARGUMENT，F 表示 FORBIDDEN，U 表示 UNSUPPORTED_CAPABILITY。"
          "H 为 Streamable HTTP，S 为 stdio，26 和 25 分别代表 2026-07-28 与 2025-11-25。"
          "每行分别列出业务请求返回 ok 与 accepted 的实际通道。其余列含独立的错误和待处理状态。"
          "短横线表示本轮未观察到对应结果。ok 仅指工具成功响应，任务结论与异步终态请看末列和对应测试。"
          "用例省略 TestPostgres 前缀。TestNativePTYKVM 和 TestNativeMatrixKVM 为独立实机验证，其余均为本机隔离用例。"
          "完整事件仅记录工具、传输、协议、类别与测试名，见 [脱敏事件](mcp-events.json)。\n")
    print("| 工具 | 所需权限 | admin | viewer | ok | accepted | 其他业务响应 | 有效回复用例 | 额外终态断言 |")
    print("| --- | --- | --- | --- | --- | --- | --- | --- | --- |")
    for tool, scopes in sorted(CONTRACT.items()):
        cases = [row for row in successful if row[0] == tool]
        states = sorted({r[3] for r in business if r[0] == tool and r[3] not in {"ok", "accepted"}})
        modes = [", ".join(sorted({MODES[r[1]] + VERSIONS[r[2]] for r in cases if r[3] == kind}))
                 for kind in ("ok", "accepted")]
        fields = [tool, ", ".join(scopes), *(wire[tool, role] for role in ROLES), *modes, ", ".join(states),
                  ", ".join(sorted({short_case(r[4]) for r in cases})), ASSERTIONS.get(tool, ("", ""))[1]]
        print("| " + " | ".join(item or "-" for item in fields) + " |")


def main():
    require(len(sys.argv) >= 2, "Choose list-pg, capture-pg, capture-pty, capture-browser, combine or report")
    action = sys.argv[1]
    if action == "list-pg":
        print(*sorted(SUITES), sep="\n")
    elif action == "capture-pg":
        emit(capture_pg(sys.stdin))
    elif action in {"capture-pty", "capture-browser"}:
        emit(capture_native(sys.stdin, PTY if action == "capture-pty" else BROWSERS))
    elif action == "combine":
        rows = sorted(validate(json.loads(line)) for line in sys.stdin)
        verify_wire(rows)
        require(len(rows) == len(set(rows)), "Duplicate events")
        print("[\n" + ",\n".join(json.dumps(row, separators=(",", ":")) for row in rows) + "\n]")
    elif action == "report":
        report([validate(row) for row in json.load(sys.stdin)])
    else:
        raise SystemExit("Unknown action")


if __name__ == "__main__":
    main()
