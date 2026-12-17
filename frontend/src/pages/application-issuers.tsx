import { useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, Section } from "@/components/page";
import { Pager } from "@/components/data-table";
import { Input } from "@/components/ui/input";
import { ApiError, fileDigest, queryPath, resource, type Page, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { Field } from "./environment-profiles";

type Issuer = {
  issuer_id: string; namespace: string; key_fingerprint: string;
  version: number; state: "active" | "expired" | "revoked"; expires_at: string;
};

function RegisterIssuer({ previous, refresh, suite }: { previous?: Issuer; refresh: () => Promise<void>; suite: boolean }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const [name, setName] = useState(previous?.namespace ?? "");
  const [key, setKey] = useState("");
  const [expiry, setExpiry] = useState("");
  const title = previous ? t("登记新公钥", "Register replacement key") : suite ? t("登记套件注册表", "Register suite registry") : t("登记签发方", "Register issuer");
  return <ActionDialog trigger={title} title={title} version={previous?.version}
    description={suite ? t("请核对测试注册表专用的命名空间和 Ed25519 公钥。仅可证明无代码项目的套件身份。", "Verify the dedicated suite registry namespace and Ed25519 public key. This key can identify suites on target-only projects.") : t("请从集成方独立核对命名空间和 Ed25519 公钥。此登记允许该签发方证明应用归属。只能填入公钥。", "Independently verify the namespace and Ed25519 public key. This issuer can attest to application identities. Enter only the public key.")}
    fields={<>
      <Field label={t("签发命名空间", "Issuer namespace")}>
        <Input required readOnly={!!previous} maxLength={127} value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label={t("Ed25519 公钥（Base64url）", "Ed25519 public key (Base64url)")}>
        <Input required autoComplete="off" spellCheck={false} maxLength={43} minLength={43} value={key} onChange={(e) => setKey(e.target.value)} />
      </Field>
      <Field label={t("公钥到期时间", "Public key expiration")}>
        <Input required type="datetime-local" value={expiry} onChange={(e) => setExpiry(e.target.value)} />
      </Field>
    </>} onSubmit={async (_, version) => {
      const service = suite ? "suite-issuers" : "application-issuers";
      const endpoint = previous ? resource(service, previous.issuer_id) + "/replace" : "/" + service;
      await api.write("POST", endpoint, { namespace: name.trim(), public_key: key.trim(), expires_at: new Date(expiry).toISOString() }, version);
      setName(""); setKey(""); setExpiry("");
      await refresh();
    }} />;
}

export function ApplicationIssuers({ suite = false }: { suite?: boolean }) {
  const service = suite ? "suite-issuers" : "application-issuers";
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const cache = useQueryClient();
  const [cursors, setCursors] = useState<string[]>([]);
  const query = useQuery({
    queryKey: [service, actor.tenant_id, actor.user_id, cursors.at(-1)],
    queryFn: ({ signal }) => api.read<Page<Issuer>>(queryPath("/" + service, { limit: 10, cursor: cursors.at(-1) }), signal),
    refetchInterval: 15000,
  });
  async function refresh() {
    setCursors([]);
    await Promise.all([service, "project", "projects", "audit"].map((name) => cache.invalidateQueries({ queryKey: [name] })));
  }
  return <Section title={suite ? t("测试套件注册表", "Test suite registries") : t("外部应用签发方", "External application issuers")} action={<RegisterIssuer refresh={refresh} suite={suite} />}>
    <p className="mb-3 text-sm text-muted-foreground">{suite ? t("每个注册表内的套件只能关联一个有效项目。更换公钥须先吊销原登记。测试目标和运行权限需另行核实。", "A suite in one registry can identify one active project. Revoke the old key before registering a replacement. Test targets and execution require separate authorization.") : t("签发方只证明应用和项目的关联。测试目标、网络和仓库写入须单独授权。更换公钥时先吊销旧登记。", "Assertions identify an application and project. Test targets, network access and repository writes require separate authorization. Revoke before replacing a key.")}</p>
    <DataState query={query}>{(data) => <>
      {data.items.length ? <ul className="divide-y rounded-md border">{data.items.map((item) =>
        <li className="flex flex-wrap items-center justify-between gap-3 p-3 text-sm" key={item.issuer_id}>
          <div className="min-w-0 grid gap-1">
            <strong className="break-all">{item.namespace}</strong>
            <span>{item.state === "active" ? t("已启用", "Active") : item.state === "expired" ? t("已到期", "Expired") : t("已吊销", "Revoked")} · {date(item.expires_at)}</span>
            <code className="break-all">{item.issuer_id}</code>
            <code className="break-all text-xs text-muted-foreground">{item.key_fingerprint}</code>
          </div>
          {item.state === "revoked" ? <RegisterIssuer previous={item} refresh={refresh} suite={suite} /> :
            <ActionDialog trigger={t("吊销公钥", "Revoke key")} title={t("吊销签发方公钥", "Revoke issuer key")} variant="destructive"
              description={suite ? t("此公钥签发的所有套件证明及关联将永久失效。重新关联须登记新公钥并提供指明原身份的新声明。", "All suite statements and bindings from this key will be permanently invalid. A replacement needs a new key and a statement naming the old identity.") : t("该签发方的全部应用证明和已绑定身份将永久失效。项目内容和测试目标保留。重新启用需要新公钥和新声明。", "All assertions and identities for this key will become permanently invalid. Projects and test targets remain. A new key and new statements are required.")}
              fields={<strong className="break-all">{item.namespace}</strong>} version={item.version}
              onSubmit={async (_, version) => {
                await api.write("DELETE", resource(service, item.issuer_id), undefined, version);
                await refresh();
              }} />}
        </li>)}</ul> : <Empty>{t("尚未登记签发方。", "No issuers registered.")}</Empty>}
      <Pager page={cursors.length + 1} next={data.next_cursor} onBack={() => setCursors(cursors.slice(0, -1))} onNext={(next) => setCursors([...cursors, next])} />
    </>}</DataState>
  </Section>;
}

type Proof = { identity: { proof_ref: string; issuer: string }; project_version: number };

export function ApplicationBinding({ project, refresh, suite = false }: { project: Project; refresh: () => Promise<number>; suite?: boolean }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const file = useRef<HTMLInputElement>(null);
  const path = resource("projects", project.project_id);
  const invalid = t("请选择签发方为当前用户和项目版本提供的声明文件。", "Select a statement issued for this user and project version.");
  return <ActionDialog trigger={suite ? t("关联外部套件", "Link external suite") : t("关联外部应用", "Link application")} title={suite ? t("验证并绑定套件", "Verify and bind suite") : t("验证并绑定应用", "Verify and bind application")}
    description={suite ? t("仅接受已登记测试注册表签发的短时 JSON 声明。改绑前先撤销旧身份，并在新声明中指明原身份 ID。不会自动执行测试。", "Import a short-lived statement from a registered suite issuer. To rebind, revoke the previous identity and identify it in a new statement. Linking does not start a run.") : t("请仅导入签发方提供的短时 JSON 声明。成功后可用该身份定位项目。测试目标和仓库权限保持不变。", "Import the short-lived JSON statement from the registered issuer to identify this project. Target and repository permissions remain unchanged.")}
    version={project.version} refreshVersion={refresh} fields={<>
      <p className="break-all text-sm">{project.project_id} · {t("项目版本", "Project version")} {project.version}</p>
      <Field label={suite ? t("套件声明文件", "Suite statement file") : t("应用声明文件", "Application statement file")}><Input ref={file} type="file" required accept="application/json,.json" /></Field>
    </>} onSubmit={async (_, version) => {
      const selected = file.current?.files?.[0];
      if (!selected || selected.size > 4096) throw new ApiError(409, "IDENTITY_UNVERIFIED", invalid);
      try {
        const raw = await selected.text();
        let statement;
        try { statement = JSON.parse(raw); } catch { throw new ApiError(409, "IDENTITY_UNVERIFIED", invalid); }
        if (!statement?.statement || !statement?.signature || statement.statement.project_id !== project.project_id ||
            Object.keys(statement).length !== 2 || typeof statement.signature !== "string" || statement.signature.length !== 86) throw new ApiError(409, "IDENTITY_UNVERIFIED", invalid);
        // No statement in the API client's retry map. Only the digest is
        // used for retries after a network interruption.
        const key = await fileDigest(selected);
        const result = await api.writeWithKey<Proof>("POST", path + (suite ? "/suite-proofs" : "/application-proofs"), key, statement, new AbortController().signal, version);
        await api.write("POST", path + "/identities", { identity: result.identity }, result.project_version);
        await refresh();
      } finally {
        if (file.current) file.current.value = "";
      }
    }} />;
}
