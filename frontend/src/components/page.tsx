import { Alert } from "./ui/alert";
import { Skeleton } from "./ui/skeleton";
import { Badge } from "./ui/badge";
import type { ReactNode } from "react";
import type { UseQueryResult } from "@tanstack/react-query";
import { AlertTriangle, RefreshCw, Database } from "lucide-react";
import { ApiError } from "@/lib/api";
import { usePreferences } from "@/lib/context";
import { cn } from "@/lib/utils";
import { Button } from "./ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "./ui/card";
import { RefreshButton } from "./refresh-button";

export function PageHeading({ title, description, action, refresh = true }: {
  title: string; description?: string; action?: ReactNode; refresh?: boolean;
}) {
  return (
    <div className="flex min-w-0 flex-wrap items-start gap-x-4 gap-y-2">
      <div className="min-w-0 flex-1 basis-56">
        <h1 className="m-0 break-words text-2xl font-bold tracking-tight">{title}</h1>
        {description && <p className="mt-1 max-w-3xl text-sm text-muted-foreground">{description}</p>}
      </div>
      {(refresh || action) && <div className="page-tools">
        {refresh && <RefreshButton />}
        {action}
      </div>}
    </div>
  );
}

export function Section({ title, description, action, children }: {
  title: string; description?: string; action?: ReactNode; children: ReactNode;
}) {
  return (
    <Card className="min-w-0">
      <CardHeader className="flex flex-wrap items-start gap-2">
        <div className="min-w-0 flex-1 basis-44">
          <CardTitle className="leading-snug">{title}</CardTitle>
          {description && <CardDescription className="mt-1">{description}</CardDescription>}
        </div>
        {action && <div className="page-tools">{action}</div>}
      </CardHeader>
      <CardContent className="min-w-0">{children}</CardContent>
    </Card>
  );
}

export type FactItem = [string, ReactNode, string?];

export function Facts({ items, className }: { items: FactItem[]; className?: string }) {
  return (
    <dl className={cn("grid gap-x-6 gap-y-4 sm:grid-cols-2 lg:grid-cols-3", className)}>
      {items.map(([label, value, itemClassName]) => (
        <div key={label} className={cn("min-w-0", itemClassName)}>
          <dt className="text-xs text-muted-foreground">{label}</dt>
          <dd className="mt-1 break-words font-medium">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

const stateLabels: Record<string, [string, string, string]> = {
  active: ["可用", "Active", "ok"],
  archived: ["已归档", "Archived", "neutral"],
  closed: ["已关闭", "Closed", "neutral"],
  delete_failed: ["删除失败", "Deletion failed", "failed"],
  deleting: ["删除中", "Deleting", "active"],
  deleted: ["已删除", "Deleted", "neutral"],
  pending: ["待处理", "Pending", "active"],
  running: ["运行中", "Running", "active"],
  uploading: ["上传中", "Uploading", "active"],
  verifying: ["验证中", "Verifying", "active"],
  published: ["已发布", "Published", "ok"],
  queued: ["已排队", "Queued", "active"],
  building: ["构建中", "Building", "active"],
  validating: ["启动验证中", "Verifying launch", "active"],
  quarantined: ["已隔离", "Quarantined", "warn"],
  enabled: ["已启用", "Enabled", "ok"],
  disabled: ["已禁用", "Disabled", "neutral"],
  deprecated: ["已退役", "Retired", "neutral"],
  provisioning: ["准备环境", "Provisioning", "active"],
  collecting_artifacts: ["收集产物", "Collecting artifacts", "active"],
  cancelling: ["取消并清理", "Cancelling and cleaning up", "warn"],
  passed: ["通过", "Passed", "ok"],
  all_passed: ["全部通过", "All passed", "ok"],
  incomplete: ["覆盖不完整", "Incomplete coverage", "warn"],
  skipped: ["已跳过", "Skipped", "neutral"],
  error: ["错误", "Error", "failed"],
  completed: ["完成", "Completed", "ok"],
  ready: ["已就绪", "Ready", "ok"],
  not_ready: ["未就绪", "Not ready", "warn"],
  resolving: ["正在解析", "Resolving", "active"],
  starting_sandbox: ["正在准备沙箱", "Preparing sandbox", "active"],
  needs_sync: ["需要同步", "Sync required", "warn"],
  needs_environment_selection: ["需要选择环境", "Select an environment", "warn"],
  needs_revalidation: ["需要复核环境", "Environment needs review", "warn"],
  succeeded: ["成功", "Succeeded", "ok"],
  failed: ["失败", "Failed", "failed"],
  blocked: ["受阻", "Blocked", "warn"],
  cancelled: ["已取消", "Cancelled", "neutral"],
  cancel_requested: ["取消中", "Cancelling", "warn"],
  exited: ["已退出", "Exited", "neutral"],
  expired: ["已到期", "Expired", "warn"],
  lost: ["连接已丢失", "Connection lost", "warn"],
  timed_out: ["已超时", "Timed out", "failed"],
  clean: ["无变更", "Clean", "ok"],
  dirty: ["有变更", "Modified", "warn"],
  idle: ["空闲", "Idle", "neutral"],
  saving: ["保存中", "Saving", "active"],
  saved_local: ["已保存到本机", "Saved locally", "ok"],
  durable: ["已持久化", "Durable", "ok"],
  replicating: ["复制中", "Replicating", "active"],
  none: ["未保存", "Unsaved", "warn"],
  unknown: ["未知", "Unknown", "neutral"],
  stale: ["数据已过期", "Stale", "warn"],
  unverified: ["未验证", "Unverified", "warn"],
  verified: ["已验证", "Verified", "ok"],
  supported: ["已支持", "Supported", "ok"],
  unsupported: ["不支持", "Unsupported", "neutral"],
  revoked: ["已撤销", "Revoked", "neutral"],
  paused: ["保留内存", "Paused", "warn"],
  hibernated: ["已休眠", "Hibernated", "neutral"],
  killed: ["已终止", "Terminated", "neutral"],
  stopped: ["已停止", "Stopped", "neutral"],
  creating: ["创建中", "Creating", "active"],
  killing: ["回收确认中", "Awaiting termination evidence", "warn"],
  cleanup_failed: ["清理失败", "Cleanup failed", "failed"],
};

export function State({ value }: { value: string }) {
  const { t } = usePreferences();
  const label = stateLabels[value.toLowerCase()];
  return <Badge variant="outline" className="label-chip" data-tone={label?.[2]} title={value}>{label ? t(label[0], label[1]) : value}</Badge>;
}

export function ErrorPanel({ error, retry }: { error: unknown; retry?: () => void }) {
  const { t } = usePreferences();
  const problem = error instanceof ApiError ? error : undefined;
  const labels: Record<string, [string, string]> = {
    AUTH_REQUIRED: ["身份验证已失效，请重新登录。", "Authentication has expired. Please sign in again."],
    FORBIDDEN: ["当前账户没有执行此操作的权限。", "Your account does not have access to this action."],
    NOT_FOUND: ["该资源不可访问。", "This resource is unavailable."],
    HOME_FILE_CONFLICT: ["文件已变化或路径冲突。请核对托管文件后重试。", "The file changed or its path conflicts. Check managed files and retry."],
    OUTBOUND_DISABLED: ["项目未启用所需网络授权，请联系管理员。", "Ask an administrator to enable the required project grant."],
    OUTBOUND_POLICY_IN_USE: ["该出站配置仍被项目或沙箱引用，无法删除。请先解除引用后再试。", "This outbound profile is still referenced by projects or sandboxes. Remove those references before deleting it."],
    OUTBOUND_POLICY_BUILT_IN: ["内置出站配置不可修改或删除。", "Built-in outbound profiles cannot be modified or deleted."],
    GUEST_NETWORK_UNVERIFIED: ["节点尚未确认当前网络策略，请稍后重新验证。", "The host has not confirmed this network policy. Verify again shortly."],
    GUEST_NETWORK_UNAVAILABLE: ["沙箱网络暂不可用，请检查授权及节点状态。", "Sandbox network unavailable. Check project access and host status."],
    GUEST_CONFIG_CONFLICT: ["配置与已有文件冲突，未覆盖原文件。", "A file conflict prevented replacement."],
    GUEST_CONFIG_INVALID: ["沙箱配置不符合要求，请检查路径、内容类型与容量。", "Check configuration paths, content type and size limits."],
    GUEST_CONFIG_STALE: ["沙箱配置已过期，请刷新后核对版本。", "Settings are stale. Refresh and review the version."],
    PROJECT_OWNER: ["项目所有者无须单独授权。", "The project owner already has access."],
    PROJECT_ARCHIVED: ["归档项目仅支持移除授权。", "Archived projects only allow removing grants."],
    PROJECT_ROLE_UNCHANGED: ["该成员已有这个项目角色。", "This member already has this project role."],
    TENANT_ROLE_CONFLICT: ["请检查成员的租户权限。管理员已可访问所有项目，查看者不能编辑项目。", "Check this member's tenant role. Administrators already have access and viewers cannot edit projects."],
    BINDING_CONFLICT: ["此会话已绑定其他项目。请先更新项目绑定。", "This session is bound to another project. Update the binding first."],
    EXPIRED: ["已超过操作期限。请刷新并核对当前状态。", "This action has expired. Refresh and check the current state."],
    UNSUPPORTED_CAPABILITY: ["当前运行环境不支持此操作。", "This operation is not supported by this environment."],
    STALE_VERSION: ["其他操作已更新这个资源。刷新版本后再保存，你输入的内容会保留。", "This resource has changed. Refresh the version before saving. Your edits will be kept."],
    ARTIFACT_QUOTA_EXCEEDED: ["账户产物空间不足，请删除已有产物或联系管理员调整配额。", "Account artifact storage is full. Delete existing artifacts or ask an administrator to adjust the quota."],
    ARTIFACT_UNVERIFIED: ["无法验证产物完整性，操作已停止。", "Could not verify the artifact. The action was stopped."],
    ARTIFACT_STREAMING_UNSUPPORTED: ["此浏览器不支持大文件流式保存。请使用支持文件系统流式保存的 Chromium 浏览器，或改用 MCP 分块读取。", "This browser cannot stream large files to disk. Use Chromium with File System Access streaming or read chunks via MCP."],
    DIGEST_UNAVAILABLE: ["请使用 HTTPS 管理台校验产物摘要。", "Use the HTTPS console to verify artifact digests."],
    WORKSPACE_BUSY: ["工作区正在使用或写入租约已到期。", "The workspace is in use or its writer lease expired."],
    QUOTA_EXCEEDED: ["当前租户的资源额度已用完。", "The tenant resource quota has been reached."],
    ATTACHMENT_UNCERTAIN: ["无法确认旧写入者已停止。请恢复原节点连接，核对停机和磁盘回执后再解绑。", "The previous writer may still be active. Reconnect the original host and verify its stop and disk receipts before detaching."],
    NATIVE_HOST_UNKNOWN: ["节点心跳尚未确认。请等待探测恢复，或选择其他已验证模板。", "The host heartbeat is unconfirmed. Wait for a probe or choose another verified template."],
    NATIVE_HOST_UNSCHEDULABLE: ["节点正在排空或维护。请等待节点恢复，或选择其他可用模板。", "This host is draining or in maintenance. Wait or choose another available template."],
    NATIVE_CAPACITY_UNAVAILABLE: ["最近采样显示节点容量不足。若刚释放沙箱，请等下一次心跳（约 5 秒）或请管理员探测节点，再核对槽位、内存和磁盘。", "The latest sample shows insufficient capacity. After releasing a sandbox, wait for the next heartbeat (about 5 seconds) or ask an admin to probe the host, then check slots, memory, and disk."],
    NATIVE_HOST_INCOMPATIBLE: ["节点不支持当前 CPU 或内存规格。请调整环境计划或选择其他模板。", "This host cannot support the CPU or memory request. Adjust the plan or choose another template."],
    NEEDS_SELECTION: ["无法唯一确定运行环境。请手选模板或固定环境计划。", "Choose a template or pinned plan to resolve this environment."],
    PLAN_STALE: ["环境计划或探测证据已失效。请重新验证后再创建。", "The environment plan or probe is stale. Revalidate before creating a sandbox."],
    ENVIRONMENT_BLOCKED: ["当前策略阻止启动。请检查环境绑定和配置要求。", "A policy blocks startup. Review environment bindings and requirements."],
    ENVIRONMENT_INCOMPATIBLE: ["已验证的环境无法满足当前依赖。请调整需求或先验证其他模板。", "No verified environment matches the dependencies. Adjust the requirements or verify another template."],
    PLAN_EXPIRED: ["固定预览已过期，请重新生成。", "The pinned preview has expired. Generate a new preview."],
    ENVIRONMENT_REVALIDATION_REQUIRED: ["计划、目标或环境已变化，请重新预检。", "The plan, target, or environment changed. Run preflight again."],
    MATRIX_TOO_LARGE: ["测试矩阵超出计划或租户预算。请调整组合、并行、尝试次数或运行时长。", "The test matrix exceeds the plan or tenant budget. Check cell, parallelism, attempt, and time limits."],
  };
  const translated = problem && labels[problem.code];
  return (
    <Alert variant="destructive" className="flex flex-wrap items-center gap-x-4 gap-y-2">
      <AlertTriangle aria-hidden="true" className="size-4 shrink-0" />
      <div className="min-w-0 grow">
        <p>{translated ? t(translated[0], translated[1]) : problem?.message ?? t("无法连接控制面。", "The control plane is unreachable.")}</p>
        {problem && ["MATRIX_TOO_LARGE", "ENVIRONMENT_REVALIDATION_REQUIRED", "ENVIRONMENT_BLOCKED", "ENVIRONMENT_INCOMPATIBLE", "PLAN_STALE", "NEEDS_SELECTION"].includes(problem.code) &&
          <p className="break-words text-sm">{problem.message}</p>}
        {problem && <p className="break-all font-mono text-xs">{problem.code}{problem.requestID && " / " + problem.requestID}</p>}
      </div>
      {retry && <Button type="button" size="sm" variant="outline" onClick={retry}>{t("重试", "Try again")}</Button>}
    </Alert>
  );
}

export function Empty({ children, action }: { children: ReactNode; action?: ReactNode }) {
  return (
    <div className="flex min-h-32 flex-col items-center justify-center rounded-lg border border-dashed p-6 text-center text-sm text-muted-foreground">
      <Database aria-hidden="true" className="mb-3 size-9 rounded-lg bg-muted p-2 text-foreground" />
      <p>{children}</p>
      {action && <div className="mt-3">{action}</div>}
    </div>
  );
}

export function Freshness({ at, stale }: { at: number; stale?: boolean }) {
  const { t, date } = usePreferences();
  return (
    <span className="inline-flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
      {at > 0 && <time dateTime={new Date(at).toISOString()}>{t("更新于", "Updated")} {date(at)}</time>}
      {stale && <State value="stale" />}
    </span>
  );
}

export function DataState<T>({ query, children }: {
  query: UseQueryResult<T, Error>; children: (data: T) => ReactNode;
}) {
  const { t } = usePreferences();
  if (query.data === undefined) {
    if (query.isError) return <ErrorPanel error={query.error} retry={() => void query.refetch()} />;
    return (
      <div className="grid gap-3" role="status">
        <Skeleton className="h-4 w-2/3" /><Skeleton className="h-4 w-1/2" />
        <span className="flex items-center gap-2 text-sm text-muted-foreground">
        <RefreshCw aria-hidden="true" className="size-4 motion-safe:animate-spin" />
        {t("正在读取数据", "Loading data")}</span>
      </div>
    );
  }
  return (
    <div className="flex min-w-0 flex-col gap-3" aria-busy={query.isFetching}>
      {query.isError && <ErrorPanel error={query.error} retry={() => void query.refetch()} />}
      {children(query.data)}
    </div>
  );
}
