import { DatePicker } from "@/components/date-picker";
import { Choice, ChoiceItem } from "@/components/choice";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { useId, useState, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { Pager } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ApiError, queryPath, resource, type Actor, type Page, type Tenant } from "@/lib/api";
import { DEFAULT_ARTIFACT_QUOTA_BYTES, formatArtifactBytes, MAX_ARTIFACT_QUOTA_BYTES, parseArtifactQuota } from "@/lib/artifacts";
import { useApi, usePreferences } from "@/lib/context";

import { CredentialNotice, PasswordField, UsernameField, credentialError, validatePassword } from "@/components/password-fields";

type Role = Actor["role"];
type Member = {
  user_id: string;
  username?: string;
  password_version?: number;
  password_suspended?: boolean;
  must_change_password?: boolean;
  name: string;
  role: Role;
  version: number;
  revoked_at: string | null;
  artifact_quota_bytes?: number;
};
type KeySummary = {
  api_key_id: string;
  user_id: string;
  user_name: string;
  role: Role;
  name: string;
  prefix: string;
  created_at: string;
  expires_at: string;
  revoked_at: string | null;
  state: "active" | "expired" | "revoked";
  current: boolean;
};
type Issuance = { api_key_id: string; name: string } & ({ replayed: false; token: string } | { replayed: true });

function useRoles() {
  const { t } = usePreferences();
  return {
    admin: t("管理员", "Administrator"),
    member: t("成员", "Member"),
    viewer: t("查看者", "Viewer"),
  };
}

function useRefreshAccess() {
  const { actor } = useApi();
  const cache = useQueryClient();
  return () => {
    for (const name of ["members", "member", "api-keys", "audit"]) {
      void cache.invalidateQueries({ queryKey: [name, actor.tenant_id] });
    }
  };
}

function Restricted() {
  const { t } = usePreferences();
  return <div className="page"><Empty>{t("仅租户管理员可管理成员与 API 密钥。", "Only tenant administrators can manage members and API keys.")}</Empty></div>;
}

function memberKeys(id: string) {
  return queryPath("/api-keys", { user_id: id });
}

export function TenantDirectory() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const tenant = useQuery({
    queryKey: ["tenant", actor.tenant_id],
    queryFn: ({ signal }) => api.read<Tenant>(resource("tenants", actor.tenant_id), signal),
    enabled: actor.role === "admin",
  });
  if (actor.role !== "admin") return <Restricted />;
  return <div className="page">
    <PageHeading title={t("当前租户", "Current tenant")} />
    <DataState query={tenant}>{(item) => <Section title={item.name} action={<Freshness at={tenant.dataUpdatedAt} stale={tenant.isError} />}>
      <Facts items={[
        [t("租户 ID", "Tenant ID"), item.tenant_id],
        [t("我的成员 ID", "My member ID"), actor.user_id],
        [t("项目上限", "Project limit"), item.project_limit.toLocaleString()],
      ]} />
      <nav className="mt-5 flex flex-wrap gap-x-6 gap-y-3 border-t pt-4" aria-label={t("租户管理", "Tenant administration")}>
        <Link className="console-link" to="/users">{t("成员与角色", "Members and roles")}</Link>
        <Link className="console-link" to="/api-keys">{t("API 密钥", "API keys")}</Link>
        <Link className="console-link" to="/settings">{t("编辑配额", "Edit quotas")}</Link>
        <Link className="console-link" to="/audit">{t("查看审计日志", "View audit log")}</Link>
      </nav>
    </Section>}</DataState>
  </div>;
}

function RoleField({ value, onChange }: { value: Role; onChange: (role: Role) => void }) {
  const { t } = usePreferences();
  const field = useId();
  const roles = useRoles();
  return <div className="grid gap-2">
    <Label htmlFor={field}>{t("租户角色", "Tenant role")}</Label>
    <Choice id={field} value={value} onValueChange={(choice) => onChange(choice as Role)}>
      {(["viewer", "member", "admin"] as const).map((role) => <ChoiceItem key={role} value={role}>{roles[role]}</ChoiceItem>)}
    </Choice>
    <p className="text-sm text-muted-foreground">{{
      viewer: t("可查看获授权的项目。", "Can read authorized projects."),
      member: t("可创建项目，并编辑获授权的工作区。", "Can create projects and edit authorized workspaces."),
      admin: t("可管理租户、全部项目及其他成员的密钥。", "Can manage this tenant, all its projects and other members’ keys."),
    }[value]}</p>
  </div>;
}

function CreateMember({ created }: { created: (member: Member) => void }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const [role, setRole] = useState<Role>("viewer");
  return <ActionDialog trigger={t("添加成员", "Add member")} title={t("创建成员", "Create member")}
    description={t("创建后可为这个成员签发独立密钥。", "You can issue a separate key after creating this member.")}
    name={{ label: t("成员名称", "Member name") }} fields={<RoleField value={role} onChange={setRole} />}
    onSubmit={async (name) => {
      created(await api.write<Member>("POST", "/users", { name, role }));
      setRole("viewer");
    }} />;
}

function MemberPassword({ member, onSaved }: { member: Member; onSaved: (fresh: Member) => void }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const refresh = useRefreshAccess();
  const [target, setTarget] = useState<Member>();
  const [pending, setPending] = useState(false);
  const [problem, setProblem] = useState<string>();
  const blocked = problem === "STALE_VERSION" || problem === "UNCERTAIN";
  const label = member.username ? t("重置密码", "Reset password") : t("设置登录", "Set up sign-in");
  return <Dialog open={!!target} onOpenChange={(open) => {
    if (pending) return;
    setProblem(undefined);
    setTarget(open ? member : undefined);
  }}>
    <DialogTrigger asChild><Button size="sm" variant="outline">{label}</Button></DialogTrigger>
    {target && <DialogContent className="max-h-[90dvh] overflow-y-auto" showCloseButton={!pending}>
      <DialogHeader>
        <DialogTitle className="break-all">{label} · {target.name}</DialogTitle>
        <DialogDescription>{t("该成员的现有网页登录将失效。请安全传递临时密码，成员下次登录时必须修改。API 密钥保持有效。",
          "This ends the member’s web sessions. Share the temporary password securely. They must change it on sign-in. API keys remain valid.")}</DialogDescription>
      </DialogHeader>
      <form className="grid gap-4" onSubmit={async (event) => {
        event.preventDefault();
        if (pending || blocked) return;
        const form = event.currentTarget;
        const data = new FormData(form);
        const username = String(data.get("username"));
        const next = String(data.get("next"));
        if (!/^[a-z][a-z0-9._-]{2,31}$/.test(username)) return setProblem("USERNAME");
        const validation = validatePassword(next, String(data.get("confirm")));
        if (validation) return setProblem(validation);
        setPending(true);
        setProblem(undefined);
        try {
          const fresh = await api.setMemberPassword<Member>(target.user_id, target.version, target.password_version ?? 0, username, next);
          if (fresh.username !== username || !fresh.must_change_password) throw new Error();
          onSaved(fresh);
          setTarget(undefined);
        } catch (error) {
          setProblem(credentialError(error));
        } finally {
          form.reset();
          refresh();
          setPending(false);
        }
      }}>
        <UsernameField initial={target.username} setup />
        <PasswordField name="next" label={t("临时密码", "Temporary password")} hint />
        <PasswordField name="confirm" label={t("确认临时密码", "Confirm temporary password")} />
        <CredentialNotice code={problem} />
        <DialogFooter>
          <Button type="button" variant="outline" disabled={pending} onClick={() => setTarget(undefined)}>{t("取消", "Cancel")}</Button>
          <Button type="submit" disabled={pending || blocked}>{t("保存登录设置", "Save sign-in settings")}</Button>
        </DialogFooter>
      </form>
    </DialogContent>}
  </Dialog>;
}

function ArtifactQuotaAction({ member, changed, refreshVersion }: {
  member: Member; changed: (member: Member) => void; refreshVersion: () => Promise<number>;
}) {
  const { api } = useApi();
  const { t } = usePreferences();
  const field = useId();
  const currentQuota = member.artifact_quota_bytes ?? DEFAULT_ARTIFACT_QUOTA_BYTES;
  const [value, setValue] = useState(String(currentQuota));
  const parsed = parseArtifactQuota(value);
  const valid = parsed !== null;
  return <ActionDialog trigger={t("产物配额", "Artifact quota")}
    title={t("设置产物配额", "Set artifact quota")}
    description={t(`设置 ${member.name} 可占用的账户产物空间。默认 10 GiB，最大 10 TiB；超出配额时新保存的产物会被拒绝，已保存的产物不受影响。`,
      `Set ${member.name}’s account artifact storage quota. Default 10 GiB, maximum 10 TiB. New saves over quota are rejected; existing artifacts remain.`)}
    variant="outline" version={member.version} refreshVersion={refreshVersion}
    onPrepare={() => setValue(String(member.artifact_quota_bytes ?? DEFAULT_ARTIFACT_QUOTA_BYTES))}
    submitDisabled={!valid || parsed === currentQuota}
    fields={<div className="grid min-w-0 gap-2">
      <Label htmlFor={field}>{t("产物配额（字节）", "Artifact quota (bytes)")}</Label>
      <Input id={field} name="artifact_quota_bytes" type="number" inputMode="numeric" min={0}
        max={MAX_ARTIFACT_QUOTA_BYTES} step={1} value={value} aria-invalid={!valid}
        onChange={(event) => setValue(event.target.value)} />
      {valid
        ? <p className="text-xs text-muted-foreground">{t(
          `当前设置为 ${formatArtifactBytes(parsed)}（${parsed} 字节）；允许 0 至 ${formatArtifactBytes(MAX_ARTIFACT_QUOTA_BYTES)}。`,
          `Current setting: ${formatArtifactBytes(parsed)} (${parsed} bytes). Allowed range: 0 to ${formatArtifactBytes(MAX_ARTIFACT_QUOTA_BYTES)}.`)}</p>
        : <p role="alert" className="text-sm text-destructive">{t(
          "请输入 0 至 10995116277760 的整数（最多 10 TiB）。",
          "Enter a whole number from 0 to 10995116277760 (up to 10 TiB).")}</p>}
    </div>}
    onSubmit={async (_, version) => {
      if (parsed === null) throw new ApiError(400, "INVALID_ARGUMENT", t(
        "请输入 0 至 10995116277760 的整数（最多 10 TiB）。",
        "Enter a whole number from 0 to 10995116277760 (up to 10 TiB)."));
      const fresh = await api.write<Member>("PATCH", resource("users", member.user_id) + "/membership", {
        role: member.role, revoked: member.revoked_at ? true : false, artifact_quota_bytes: parsed,
      }, version);
      changed(fresh);
    }} />;
}

function MembershipActions({ member, changed }: { member: Member; changed: (member: Member) => void }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [role, setRole] = useState<Role>();
  const id = member.user_id;
  const path = resource("users", id);
  const disabled = !!member.revoked_at;
  const refreshVersion = async () => {
    const current = await api.read<Member>(path);
    changed(current);
    return current.version;
  };
  const save = async (input: { role: Role; revoked?: boolean }, version?: number) => {
    changed(await api.write<Member>("PATCH", path + "/membership", input, version));
    setRole(undefined);
  };
  return <div className="flex items-center gap-2">
    <Button asChild size="sm" variant="outline"><Link to={memberKeys(id)}>{t("管理密钥", "Manage keys")}</Link></Button>
    <ArtifactQuotaAction member={member} changed={changed} refreshVersion={refreshVersion} />
    {id === actor.user_id ? <span className="text-sm text-muted-foreground">{t("当前账户", "Your account")}</span> : <>
      {!disabled && <ActionDialog trigger={t("修改角色", "Change role")} title={t("保存角色", "Save role")}
        description={t(`修改后，${member.name} 的现有密钥将按新角色授权。`, `Existing keys for ${member.name} will use the new role.`)}
        version={member.version} refreshVersion={refreshVersion} variant="outline"
        fields={<RoleField value={role ?? member.role} onChange={setRole} />} submitDisabled={!role || role === member.role}
        onSubmit={(_, version) => save({ role: role ?? member.role }, version)} />}
      <ActionDialog key={String(disabled)} trigger={disabled ? t("恢复成员", "Restore member") : t("停用成员", "Disable member")}
        title={disabled ? t("确认恢复成员", "Confirm restoration") : t("确认停用成员", "Confirm deactivation")}
        description={disabled
          ? t(`恢复 ${member.name} 的成员身份。旧密钥保持撤销状态，需要重新签发。`, `Restore ${member.name}’s membership. Previously revoked keys will stay revoked.`)
          : t(`停用 ${member.name} 会撤销其全部 API 密钥。恢复身份后需签发新密钥。`, `Disabling ${member.name} revokes all their API keys. Restoring membership requires new keys.`)}
        variant={disabled ? "outline" : "destructive"} version={member.version} refreshVersion={refreshVersion}
        onSubmit={(_, version) => save({ role: member.role, revoked: !disabled }, version)} />
    </>}
  </div>;
}

function useDirectoryPager() {
  const [cursors, setCursors] = useState<string[]>([]);
  return {
    cursor: cursors.at(-1),
    reset: () => setCursors([]),
    render: (next: string | null) => <Pager page={cursors.length + 1} next={next}
      onBack={() => setCursors((values) => values.slice(0, -1))}
      onNext={(cursor) => setCursors((values) => [...values, cursor])} />,
  };
}

// Keep rows keyed by resource so refetches preserve open dialogs and their original versions.
function DirectoryTable({ label, headers, children }: { label: string; headers: string[]; children: ReactNode }) {
  return <div className="overflow-hidden rounded-md border">
    <Table aria-label={label} className="directory-table">
      <TableHeader>
        <TableRow className="group/row">
          {headers.map((header) => <TableHead key={header} scope="col" className="text-muted-foreground">{header}</TableHead>)}
        </TableRow>
      </TableHeader>
      <TableBody>
        {children}
      </TableBody>
    </Table>
  </div>;
}

export function MemberDirectory() {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const roles = useRoles();
  const pager = useDirectoryPager();
  const refresh = useRefreshAccess();
  const [notice, setNotice] = useState("");
  const query = useQuery({
    queryKey: ["members", actor.tenant_id, pager.cursor],
    enabled: actor.role === "admin",
    queryFn: ({ signal }) => api.read<Page<Member>>(queryPath("/users", { limit: 25, cursor: pager.cursor }), signal),
    refetchInterval: 15_000,
  });
  if (actor.role !== "admin") return <Restricted />;
  if (query.isError) return <div className="page"><ErrorPanel error={query.error} retry={() => void query.refetch()} /></div>;
  return <div className="page">
    <PageHeading title={t("成员与角色", "Members and roles")}
      action={<>
        <Freshness at={query.dataUpdatedAt} />
        <CreateMember created={(member) => {
          setNotice(t(`已添加 ${member.name}，可在“管理密钥”中签发访问凭证。`, `${member.name} added. Use Manage keys to issue credentials.`));
          pager.reset();
          refresh();
        }} />
      </>} />
    {notice && <p role="status">{notice}</p>}
    <section className="min-w-0" aria-label={t("租户成员", "Tenant members")}>
      <DataState query={query}>{(page) => <>
        {!page.items.length ? <Empty>{t("没有可见的成员。", "No visible members.")}</Empty> :
        <DirectoryTable label={t("成员列表", "Member list")} headers={[t("成员", "Member"), t("角色", "Role"), t("产物配额", "Artifact quota"), t("状态", "Status"), t("操作", "Actions")]}>
          {page.items.map((member) => {
            const quota = member.artifact_quota_bytes ?? DEFAULT_ARTIFACT_QUOTA_BYTES;
            return <TableRow key={member.user_id} className="group/row">
            <TableCell>
              <strong className="break-all">{member.name}</strong>
              <p className="mt-1 break-all font-mono text-xs text-muted-foreground">{member.user_id}</p>
              {member.username && <p className="mt-1 break-all text-sm">
                {t("用户名", "Username")} · {member.username}
                {member.password_suspended ? t("（需重置密码）", " (reset required)") : member.must_change_password && t("（待改密）", " (password change required)")}
              </p>}
            </TableCell>
            <TableCell>{roles[member.role]}</TableCell>
            <TableCell><span className="tabular-nums" title={`${quota} B`}>{formatArtifactBytes(quota)}</span></TableCell>
            <TableCell>
              <State value={member.revoked_at ? "revoked" : "active"} />
              {member.revoked_at && <time className="ms-2 text-xs text-muted-foreground" dateTime={member.revoked_at}>{date(member.revoked_at)}</time>}
            </TableCell>
            <TableCell>
              <div className="flex gap-2">
                {window.location.protocol === "https:" && !member.revoked_at && member.user_id !== actor.user_id &&
                  <MemberPassword member={member} onSaved={(fresh) => setNotice(t(`已设置 ${fresh.name} 的登录名 ${fresh.username}，下次登录时需修改密码。`,
                    `Sign-in set for ${fresh.name} as ${fresh.username}. A password change is required on sign-in.`))} />}
                <MembershipActions member={member} changed={(fresh) => {
                  setNotice(t(`${fresh.name} 的成员版本为 ${fresh.version}。`, `Membership version for ${fresh.name} is ${fresh.version}.`));
                  refresh();
                }} />
              </div>
            </TableCell>
          </TableRow>;
          })}
        </DirectoryTable>}
        {pager.render(page.next_cursor)}
      </>}</DataState>
    </section>
  </div>;
}

function IssueKey({ member, issued }: { member: Member; issued: (result: Issuance) => void }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const [expiry, setExpiry] = useState("");
  const field = useId();
  return <ActionDialog trigger={t("签发密钥", "Issue key")} title={t("签发 API 密钥", "Issue API key")}
    description={t(`为 ${member.name} 签发凭证。密钥只在本次签发后显示一次。`, `Issue credentials for ${member.name}. The key is only shown once.`)}
    name={{ label: t("密钥名称", "Key name") }}
    fields={<div className="grid min-w-0 gap-2">
      <Label htmlFor={field}>{t("到期时间（本地时间）", "Expiration (local time)")}</Label>
      <DatePicker step={1} id={field} value={expiry} onValueChange={(choice) => setExpiry(choice)} required />
    </div>}
    submitDisabled={!expiry}
    onSubmit={async (name) => {
      const expires = new Date(expiry);
      if (!(expires.getTime() > Date.now())) {
        throw new ApiError(400, "INVALID_ARGUMENT", t("请选择将来的到期时间。", "Choose an expiration in the future."));
      }
      const result = await api.write<Issuance>("POST", "/api-keys", {
        user_id: member.user_id, name, expires_at: expires.toISOString(),
      });
      setExpiry("");
      issued(result);
    }} />;
}

function IssuanceReceipt({ value, close }: { value: Issuance; close: () => void }) {
  const { t } = usePreferences();
  const [revealed, setRevealed] = useState(false);
  const id = useId();
  return <Dialog open onOpenChange={(open) => { if (!open) close(); }}>
    <DialogContent className="max-h-[calc(100dvh-2rem)] overflow-y-auto">
      <DialogHeader>
        <DialogTitle>{value.replayed ? t("密钥已签发", "Key already issued") : t("保存新密钥", "Save your new key")}</DialogTitle>
        <DialogDescription>{value.replayed
          ? t("这是先前请求的回执。无法再次读取密钥。若未保存，请撤销这一项后重新签发。", "This request was already processed. Revoke and replace the key if you did not save it.")
          : t("请将完整密钥复制到受控凭据库。关闭后无法再次查看。", "Copy the full key into a secure credential store. You cannot view it again after closing.")}</DialogDescription>
      </DialogHeader>
      <div className="min-w-0 break-all">
        <strong>{value.name}</strong>
        <p className="font-mono text-sm text-muted-foreground">{value.api_key_id}</p>
      </div>
      {!value.replayed && <div className="grid min-w-0 gap-2">
        <Label htmlFor={id}>{t("一次性显示的密钥", "One-time key display")}</Label>
        <Input id={id} readOnly autoComplete="off" type={revealed ? "text" : "password"} value={value.token}
          onFocus={(event) => event.target.select()} className="font-mono" />
        <Button className="justify-self-start" type="button" variant="outline" size="sm" aria-pressed={revealed} onClick={() => setRevealed(!revealed)}>
          {revealed ? t("隐藏密钥", "Hide key") : t("显示完整密钥", "Reveal key")}
        </Button>
      </div>}
      <DialogFooter>
        <Button type="button" onClick={close}>{t("关闭回执", "Close receipt")}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>;
}

export function KeyDirectory() {
  const { actor } = useApi();
  const [params] = useSearchParams();
  const selected = params.get("user_id") ?? "";
  if (actor.role !== "admin") return <Restricted />;
  return <CredentialList key={selected} selected={selected} />;
}

function CredentialList({ selected }: { selected: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const roles = useRoles();
  const pager = useDirectoryPager();
  const refresh = useRefreshAccess();
  const [receipt, setReceipt] = useState<Issuance>();
  const [notice, setNotice] = useState("");
  const subject = useQuery({
    queryKey: ["member", actor.tenant_id, selected],
    enabled: !!selected,
    queryFn: ({ signal }) => api.read<Member>(resource("users", selected), signal),
    refetchInterval: 15_000,
  });
  const keys = useQuery({
    queryKey: ["api-keys", actor.tenant_id, selected, pager.cursor],
    queryFn: ({ signal }) => api.read<Page<KeySummary>>(queryPath("/api-keys", {
      limit: 25, cursor: pager.cursor, user_id: selected || undefined,
    }), signal),
    refetchInterval: 10_000,
  });
  const lostAccess = [keys.error, subject.error].some(
    (error) => error instanceof ApiError && [401, 403, 404].includes(error.status),
  );
  // A one-time credential must not reappear after an authorization failure,
  // even if the user regains administrator access in a later refresh.
  if (receipt && (lostAccess || subject.data?.revoked_at ||
    keys.data?.items.some((item) => item.api_key_id === receipt.api_key_id && item.state !== "active"))) {
    setReceipt(undefined);
  }
  const receiptView = receipt && <IssuanceReceipt value={receipt} close={() => setReceipt(undefined)} />;
  if (keys.isError || subject.isError) {
    const failed = keys.isError ? keys : subject;
    return <div className="page">
      {!lostAccess && receiptView}
      <Link className="console-link" to="/users">{t("返回成员列表", "Back to members")}</Link>
      <ErrorPanel error={failed.error} retry={() => void failed.refetch()} />
    </div>;
  }
  return <div className="page">
    <PageHeading title={t("API 密钥", "API keys")}
      action={<>
        <Freshness at={keys.dataUpdatedAt} />
        <Link className="console-link" to="/audit">{t("查看审计日志", "View audit log")}</Link>
        <Link className="console-link" to="/users">{t("从成员列表签发密钥", "Issue a key from the member list")}</Link>
      </>} />
    {selected && <DataState query={subject}>{(member) =>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-0">
          <span className="break-all font-semibold">{member.name}</span> · {roles[member.role]}
          <p className="break-all font-mono text-xs text-muted-foreground">{member.user_id}</p>
          <p className="text-xs text-muted-foreground">{t("产物配额", "Artifact quota")} · {formatArtifactBytes(member.artifact_quota_bytes ?? DEFAULT_ARTIFACT_QUOTA_BYTES)}</p>
        </div>
        <div className="page-tools">
          <Link to="/api-keys" className="console-link">{t("全部密钥", "All keys")}</Link>
          {member.revoked_at ? <State value="revoked" /> : <IssueKey member={member} issued={(value) => {
            setNotice("");
            setReceipt(value);
            pager.reset();
            refresh();
          }} />}
        </div>
      </div>
    }</DataState>}
    {receiptView}
    {notice && <p role="status">{notice}</p>}
    <section className="min-w-0" aria-label={t("访问凭证", "Access credentials")}>
      <DataState query={keys}>{(page) => <>
        {!page.items.length ? <Empty>{t("尚未签发密钥。", "No keys issued yet.")}</Empty> :
          <DirectoryTable label={t("密钥列表", "Key list")} headers={[t("密钥", "Key"), t("状态", "Status"), t("有效期", "Validity"), t("操作", "Actions")]}>
            {page.items.map((item) => <TableRow className="group/row" key={item.api_key_id}>
              <TableCell>
                <strong className="break-all">{item.name}</strong>
                <p className="mt-1 break-all font-mono text-xs text-muted-foreground">{item.prefix}… · {item.api_key_id}</p>
                {!selected && <Link className="console-link inline-block break-all" to={memberKeys(item.user_id)}>
                  {item.user_name} · {roles[item.role]}
                </Link>}
              </TableCell>
              <TableCell>
                <State value={item.state} />
                {item.current && <span className="label-chip" data-tone="active">{t("本次登录", "Signed in with this key")}</span>}
              </TableCell>
              <TableCell className="text-sm text-muted-foreground">
                <p>{t("签发", "Issued")} <time dateTime={item.created_at}>{date(item.created_at)}</time></p>
                <p>{t("到期", "Expires")} <time dateTime={item.expires_at}>{date(item.expires_at)}</time></p>
                {item.revoked_at && <p>{t("撤销", "Revoked")} <time dateTime={item.revoked_at}>{date(item.revoked_at)}</time></p>}
              </TableCell>
              <TableCell>
                {item.current ? <p className="text-sm text-muted-foreground">{t("请使用其他管理员密钥登录后撤销。", "Sign in with a different administrator key to revoke this one.")}</p>
                  : item.state === "active" && <ActionDialog trigger={t("撤销密钥", "Revoke key")} title={t("确认撤销密钥", "Confirm revocation")}
                    variant="destructive"
                    description={t(`撤销 ${item.user_name} 的“${item.name}”（${item.prefix}…）后，该凭证将无法继续使用。`,
                      `Revoke “${item.name}” (${item.prefix}…) for ${item.user_name}. This credential will stop working.`)}
                    onSubmit={async () => {
                      await api.write("DELETE", resource("api-keys", item.api_key_id));
                      setNotice(t(`已撤销密钥“${item.name}”。`, `Key “${item.name}” revoked.`));
                      refresh();
                    }} />}
              </TableCell>
            </TableRow>)}
          </DirectoryTable>}
        {pager.render(page.next_cursor)}
      </>}</DataState>
    </section>
  </div>;
}
