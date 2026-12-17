import { useRef, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { useProjectAccess } from "@/components/project-access";
import { Choice, ChoiceItem } from "@/components/choice";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { Input } from "@/components/ui/input";
import type { Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { bytes } from "./model";
import { failure, invalidTarget, repositoryPath, type AuthType, type Destination, type Grant } from "./repository-model";

export type Edit = { kind: "create"; row?: never } | { kind: "rotate" | "toggle" | "revoke"; row: Grant };
const empty: Destination = { name: "", project_id: "", host: "", port: 22, username: "", repository_path: "", host_key_sha256: "" };

function TargetFields({ projects, value, change }: { projects: Project[]; value: Destination; change: (v: Destination) => void }) {
  const { t } = usePreferences();
  const issue = invalidTarget(value);
  const problems = {
    incomplete: t("选择项目并填写授权名称。", "Choose a project and enter a grant name."),
    host: t("填写精确主机名或 IPv4 和端口（1–65535）。", "Enter an exact hostname or IPv4 address and a port from 1 to 65535."),
    username: t("SSH 用户名限英文字母、数字、下划线、点和连字符。", "Use letters, digits, underscores, dots and hyphens for the SSH user."),
    path: t("只填仓库路径，不能包含 URL、空段、上级目录或选项。", "Enter a repository path without a URL, empty segments, parent directories or options."),
    fingerprint: t("请向仓库管理员核实 SSH 主机公钥的 SHA256 指纹。", "Confirm the SSH host key SHA256 fingerprint with the repository administrator."),
  };
  function field(key: keyof Destination, label: string, placeholder: string, limit: number) {
    return <Label className="grid min-w-0 gap-2">{label}
      <Input required autoComplete="off" spellCheck={false} placeholder={placeholder} maxLength={limit}
        type={key === "port" ? "number" : "text"} value={value[key] || ""}
        onChange={e => change({ ...value, [key]: key === "port" ? Number(e.target.value) : e.target.value })} />
    </Label>;
  }
  return <>
    <Label htmlFor="grant-project">{t("授权项目", "Project")}</Label>
    <Choice id="grant-project" required value={value.project_id} onValueChange={project_id => change({ ...value, project_id })}>
      <ChoiceItem value="">{t("选择项目", "Select project")}</ChoiceItem>
      {projects.map(p => <ChoiceItem key={p.project_id} value={p.project_id}>{p.name} · {p.project_id}</ChoiceItem>)}
    </Choice>
    {field("name", t("授权名称", "Grant name"), t("例如：文档仓库", "Documentation"), 64)}
    <div className="grid min-w-0 gap-3 sm:grid-cols-[1fr_7rem]">
      {field("host", t("SSH 主机", "SSH host"), "git.example.org", 253)}
      {field("port", t("SSH 端口", "SSH port"), "22", 5)}
    </div>
    {field("username", t("SSH 用户名", "SSH username"), "git", 64)}
    {field("repository_path", t("仓库路径", "Repository path"), "team/docs.git", 256)}
    {field("host_key_sha256", t("主机公钥指纹", "Host key fingerprint"), "SHA256:…", 50)}
    {issue && <p className="text-xs text-muted-foreground">{problems[issue]}</p>}
  </>;
}

async function oneTimeValue(node: HTMLInputElement, kind: AuthType) {
  if (kind === "ssh_password") {
    const text = node.value;
    node.value = "";
    if (text && bytes(text) <= 1024 && !/\p{Cc}/u.test(text)) return text;
  } else {
    const file = node.files?.[0];
    node.value = "";
    if (file && file.size > 0 && file.size <= 16384) {
      const text = await file.text();
      if (/^-----BEGIN OPENSSH PRIVATE KEY-----\n[A-Za-z0-9+/=\n]+\n-----END OPENSSH PRIVATE KEY-----\n?$/.test(text)) return text;
    }
  }
}

export function RepositoryDialog({ edit, projects, available, dismiss, refresh }: {
  edit: Edit; projects: Project[]; available: boolean; dismiss: () => void; refresh: () => void;
}) {
  const { api } = useApi();
  const { t } = usePreferences();
  const { row, kind } = edit;
  const [target, change] = useState<Destination>(empty);
  const [auth, setAuth] = useState<AuthType>(row?.auth_type ?? "ssh_private_key");
  const [enabled, enable] = useState(true);
  const [confirmed, confirm] = useState(false);
  const [pending, submit] = useState(false);
  const [problem, report] = useState<ReturnType<typeof failure> | "secret">();
  const input = useRef<HTMLInputElement>(null);
  const withSecret = kind === "create" || kind === "rotate";
  const needsProject = withSecret || (kind === "toggle" && !row.enabled);
  const projectID = row?.project_id ?? target.project_id;
  const access = useProjectAccess(needsProject ? projectID : undefined);
  const writable = access.isSuccess && access.data.project_id === projectID && access.data.can_write && access.data.state === "active";
  const blocked = needsProject && (!available || !writable);
  const loaded = problem === "limit" || problem === "unavailable" || problem === "unknown" || problem === "stale" || problem === "forbidden";
  const disabled = pending || !confirmed || loaded || blocked || (!row && !!invalidTarget(target));
  const title = kind === "create" ? t("保存仓库授权", "Save repository access") :
    kind === "rotate" ? t("轮换凭据", "Rotate credential") :
    kind === "revoke" ? t("撤销授权", "Revoke access") :
    row.enabled ? t("停用授权", "Pause access") : t("启用授权", "Enable access");
  const messages = {
    secret: t("凭据格式或大小不符，请重新选择文件或输入密码。", "Invalid credential format or size. Choose the file or enter the password again."),
    limit: t("已达 16 条授权上限。请先撤销不再使用的授权。", "Limit of 16 grants reached. Revoke an unused grant first."),
    unavailable: t("仓库授权服务暂不可用，请稍后刷新。", "Repository access is unavailable. Refresh later."),
    unknown: t("未能确认操作结果，请先刷新列表核实，避免重复提交。", "Result unknown. Refresh and check the grant before retrying."),
    stale: t("授权已变化，请刷新并重新核对版本。", "This grant changed. Refresh and review its version."),
    forbidden: t("授权不可用或没有权限，请刷新。", "Access unavailable or permission denied. Refresh to check."),
    conflict: t("授权状态冲突，请核对现有记录。", "Conflicting grant state. Check the existing entry."),
    invalid: t("请检查主机、路径、指纹与凭据格式。私钥必须是未加密的 OpenSSH 格式。", "Check the host, path, fingerprint and credential. Only unencrypted OpenSSH private keys are supported."),
  };
  function changeDestination(next: Destination) {
    if (input.current && (target.project_id !== next.project_id || target.host !== next.host ||
        target.port !== next.port || target.username !== next.username ||
        target.repository_path !== next.repository_path || target.host_key_sha256 !== next.host_key_sha256)) {
      input.current.value = "";
    }
    change(next);
    confirm(false);
  }

  async function commit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (disabled) return;
    submit(true);
    report(undefined);
    try {
      const url = row ? repositoryPath + "/" + encodeURIComponent(row.access_id) : repositoryPath;
      if (withSecret) {
        const secret = input.current && await oneTimeValue(input.current, auth);
        if (!secret) { report("secret"); return; }
        await api.changeRepositoryAccess(url, row ? "PATCH" : "POST",
          { ...(!row && { ...target, name: target.name.trim(), enabled }), auth_type: auth, secret }, row?.version);
      } else if (kind === "revoke") {
        await api.changeRepositoryAccess(url, "DELETE", undefined, row.version);
      } else {
        await api.changeRepositoryAccess(url, "PATCH", { enabled: !row.enabled }, row.version);
      }
      toast.success(t("仓库授权已更新", "Repository access updated"));
      dismiss();
      refresh();
    } catch (error) {
      report(failure(error));
    } finally {
      if (input.current) input.current.value = "";
      submit(false);
    }
  }
  return <Dialog open onOpenChange={open => { if (!open && !pending) dismiss(); }}>
    <DialogContent showCloseButton={!pending} className="max-h-[calc(100dvh-2rem)] overflow-y-auto">
      <DialogHeader>
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>{kind === "revoke" ? t("撤销不可恢复。已克隆的副本不会被删除。", "Revocation is permanent. Existing clones are unaffected.") :
          t("只允许指定目标。更换仓库、账号或主机指纹须新建授权。轮换不会改变启用状态。",
            "Only the specified destination is allowed. Create a new grant to change the repository, user or host key. Rotation preserves the current status.")}</DialogDescription>
      </DialogHeader>
      <form autoComplete="off" className="grid gap-4" onSubmit={commit}>
        <fieldset disabled={pending} className="grid min-w-0 gap-3">
          {!row ? <TargetFields value={target} projects={projects} change={changeDestination} /> :
            <div className="grid gap-1 break-all rounded-md bg-muted p-3 text-sm">
              <strong>{row.name} · {t("版本", "Version")} {row.version}</strong>
              <span>{row.project_id}</span><code>{row.username}@{row.host}:{row.port}</code><code>{row.repository_path}</code>
              <code className="text-xs">{row.host_key_sha256}</code>
            </div>}
          {blocked && projectID && !access.isPending && <p role="alert" className="text-sm text-destructive">
            {t("需要可用的授权服务和项目写权限。", "The service must be available and project write access is required.")}</p>}
          {withSecret && <>
            <Label htmlFor="grant-method">{t("认证方式", "Authentication")}</Label>
            <Choice id="grant-method" value={auth} onValueChange={v => { setAuth(v as AuthType); confirm(false); }}>
              <ChoiceItem value="ssh_private_key">{t("SSH 私钥", "SSH private key")}</ChoiceItem>
              <ChoiceItem value="ssh_password">{t("SSH 密码", "SSH password")}</ChoiceItem>
            </Choice>
            <Label htmlFor="grant-input">{auth === "ssh_private_key" ? t("私钥文件", "Private key file") : t("SSH 密码", "SSH password")}</Label>
            <Input key={auth} id="grant-input" ref={input} type={auth === "ssh_private_key" ? "file" : "password"}
              autoComplete="new-password" disabled={blocked} required spellCheck={false} />
            <p className="text-xs text-muted-foreground">{auth === "ssh_private_key"
              ? t("请选择专用的未加密 OpenSSH 私钥文件，使用 LF 换行，最大 16 KiB。", "Choose a dedicated unencrypted OpenSSH private key file with LF line endings up to 16 KiB.")
              : t("仅限此仓库的 SSH 密码，最多 1024 字节。", "Use a dedicated SSH password of at most 1024 bytes.")}
              {" "}{t("提交后不能查看或取回。请不要将凭据写入 HOME 文件或环境变量。", "Submitted credentials cannot be retrieved. Keep them out of HOME files and environment variables.")}</p>
          </>}
          {!row && <Label><Checkbox checked={enabled} onCheckedChange={v => { enable(v === true); confirm(false); }} />
            {t("启用并在下次冷启动时绑定本人同项目沙箱", "Enable and bind to my sandboxes in this project on their next cold start")}</Label>}
          <Label><Checkbox checked={confirmed} onCheckedChange={v => confirm(v === true)} />
            {kind === "revoke" ? t("确认永久撤销", "Confirm permanent revocation") : t("已核对项目、目标仓库和主机指纹", "I verified the project, repository and host fingerprint")}</Label>
        </fieldset>
        {problem && <p role="alert" className="text-sm text-destructive">{messages[problem]}</p>}
        <DialogFooter>
          <Button variant="outline" type="button" disabled={pending} onClick={dismiss}>{t("取消", "Cancel")}</Button>
          {loaded ? <Button type="button" onClick={() => { dismiss(); refresh(); }}>{t("刷新授权列表", "Refresh grants")}</Button>
            : <Button variant={kind === "revoke" ? "destructive" : "default"} disabled={disabled} type="submit">{title}</Button>}
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>;
}
