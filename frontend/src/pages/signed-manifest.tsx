import { useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { ActionDialog } from "@/components/action-dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ApiError, fileDigest, resource, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { Field } from "./environment-profiles";

type Hint = { kind: string; issuer: string; proof_ref: string; credential_free_fingerprint: string };

function publicProof(h: Hint) {
  return h.kind === "platform_manifest" && h.issuer === "runisle" && /^mf1_[A-Za-z0-9_-]{86}$/.test(h.proof_ref) ||
    h.kind === "test_suite" && h.issuer !== "runisle" && /^suite-proof_[a-z0-9]+$/.test(h.proof_ref);
}

export function IssueManifest({ project, refresh }: { project: Project; refresh: () => Promise<number> }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const [expiry, setExpiry] = useState("");
  const title = t("签发清单证明", "Sign manifest");
  return <ActionDialog trigger={title} title={title} version={project.version} refreshVersion={refresh}
    description={t("为当前项目修订登记签名。签发后在身份列表下载证明，可从项目列表使用此文件查找项目。访问权限不变。", "Register a signature for the current revision. Download its proof from the identity list and use it on the projects page. Access permissions are unchanged.")}
    fields={<>
      <code className="break-all text-xs">{project.project_revision_manifest_id}</code>
      <Field label={t("证明到期时间", "Proof expiration")}><Input type="datetime-local" required value={expiry} onChange={(event) => setExpiry(event.target.value)} /></Field>
    </>}
    onSubmit={async (_, version) => {
      await api.write("POST", resource("projects", project.project_id) + "/manifest-signatures", {
        project_revision_manifest_id: project.project_revision_manifest_id, expires_at: new Date(expiry).toISOString(),
      }, version);
      await refresh();
      setExpiry("");
    }} />;
}

export function SavePublicProof({ identity }: { identity: Project["identities"][number] }) {
  const { t } = usePreferences();
  const hint = { kind: identity.kind, issuer: identity.issuer, proof_ref: identity.verification.proof_ref, credential_free_fingerprint: identity.credential_free_fingerprint };
  if (!publicProof(hint)) return null;
  return <Button type="button" variant="outline" className="w-fit" onClick={() => {
    const url = URL.createObjectURL(new Blob([JSON.stringify(hint)], { type: "application/json" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = "runisle-" + identity.kind + ".json";
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }}>{identity.kind === "test_suite" ? t("下载套件证明", "Download suite proof") : t("下载清单证明", "Download manifest proof")}</Button>;
}

export function ResolvePublicProof() {
  const { api } = useApi();
  const { t } = usePreferences();
  const input = useRef<HTMLInputElement>(null);
  const navigate = useNavigate();
  const invalid = t("未找到可访问的项目。请核对文件、身份状态和当前账号。", "No accessible project was found. Check the file, status and current account.");
  return <ActionDialog variant="outline" trigger={t("凭证明找回项目", "Find by proof")} title={t("验证项目证明", "Verify project proof")}
    description={t("选择从项目身份列表下载的清单或套件证明。验证成功后打开已授权项目。不会启动沙箱。", "Select a manifest or suite proof from the identity list. Verification opens the authorized project without starting a sandbox.")}
    fields={<Field label={t("项目证明文件", "Project proof file")}><Input type="file" ref={input} accept=".json,application/json" required /></Field>}
    onSubmit={async () => {
      const file = input.current?.files?.[0];
      if (!file || file.size > 2048) throw new ApiError(409, "IDENTITY_UNVERIFIED", invalid);
      try {
        let h: Hint;
        try { h = JSON.parse(await file.text()); } catch { throw new ApiError(409, "IDENTITY_UNVERIFIED", invalid); }
        if (!h || Object.keys(h).length !== 4 || ![h.kind, h.issuer, h.credential_free_fingerprint, h.proof_ref].every((v) => typeof v === "string") ||
            !/^[a-z0-9][a-z0-9.-]{0,126}$/.test(h.issuer) || !/^sha256:[a-f0-9]{64}$/.test(h.credential_free_fingerprint) || !publicProof(h)) throw new ApiError(409, "IDENTITY_UNVERIFIED", invalid);
        const reply = await api.writeWithKey<{ status: string; selected_project_id?: string }>("POST", "/projects/resolve",
          await fileDigest(file), { hints: { identity_hints: [h] } }, new AbortController().signal);
        if (reply.status !== "matched" || !reply.selected_project_id) throw new ApiError(409, "IDENTITY_UNVERIFIED", invalid);
        navigate(resource("projects", reply.selected_project_id));
      } finally {
        if (input.current) input.current.value = "";
      }
    }} />;
}
