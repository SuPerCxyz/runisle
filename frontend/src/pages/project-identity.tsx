import { useState } from "react";
import { ActionDialog } from "@/components/action-dialog";
import { Input } from "@/components/ui/input";
import { resource, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { Field } from "./environment-profiles";

type ProofKind = "platform_manifest" | "test_suite" | "git_repository";

export function BindProjectIdentity({ project, refresh }: { project: Project; refresh: () => Promise<number> }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const [kind, setKind] = useState<ProofKind>("platform_manifest");
  const [reference, setReference] = useState(project.project_revision_manifest_id ?? "");
  const [stableID, setStableID] = useState("");
  const [issuer, setIssuer] = useState("");
  const referenceLabel = {
    platform_manifest: t("项目修订 ID", "Project revision ID"),
    test_suite: t("测试套件修订 ID", "Test suite revision ID"),
    git_repository: t("项目仓库 ID", "Project repository ID"),
  }[kind];
  return <ActionDialog trigger={t("绑定身份", "Bind identity")} title={t("绑定项目身份", "Bind project identity")}
    description={t("选择本项目已登记的证明。核验通过后，可用该证明从新会话找回项目。", "Choose a proof registered to this project. Once verified, it can identify the project in a new session.")}
    version={project.version} refreshVersion={refresh}
    fields={<>
      <Field label={t("证明类型", "Proof type")}><select value={kind} onChange={(event) => {
        const next = event.target.value as ProofKind;
        setKind(next);
        setReference(next === "platform_manifest" ? project.project_revision_manifest_id ?? "" : "");
        setStableID("");
        setIssuer("");
      }}>
        <option value="platform_manifest">{t("平台清单", "Platform manifest")}</option>
        <option value="test_suite">{t("已登记测试套件", "Registered test suite")}</option>
        <option value="git_repository">{t("已核验 Git 仓库", "Verified Git repository")}</option>
      </select></Field>
      <Field label={referenceLabel}><Input required spellCheck={false} maxLength={128} value={reference} onChange={(event) => setReference(event.target.value)} /></Field>
      {kind === "git_repository" && <Field label={t("Git 服务实例 ID", "Git provider instance ID")}><Input required spellCheck={false} maxLength={128} value={issuer} onChange={(event) => setIssuer(event.target.value)} /></Field>}
      {kind !== "platform_manifest" && <Field label={kind === "test_suite" ? t("测试套件 ID", "Test suite ID") : t("Git 服务中的稳定仓库 ID", "Stable repository ID from the Git provider")}>
        <Input required spellCheck={false} value={stableID} onChange={(event) => setStableID(event.target.value)} />
      </Field>}
    </>}
    onSubmit={async (_, version) => {
      const proof = reference.trim();
      const authority = kind === "git_repository" ? issuer.trim() : "runisle";
      const key = kind === "platform_manifest" ? proof : kind === "git_repository" ? authority + ":" + stableID.trim() : stableID.trim();
      if (!crypto.subtle) throw new Error(t("请通过 HTTPS 或 localhost 打开控制台，以计算证明指纹。", "Open the console over HTTPS or localhost to calculate the proof fingerprint."));
      const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(key)));
      const fingerprint = "sha256:" + Array.from(digest, (byte) => byte.toString(16).padStart(2, "0")).join("");
      await api.write("POST", resource("projects", project.project_id) + "/identities", {
        identity: { kind, issuer: authority, proof_ref: proof, credential_free_fingerprint: fingerprint },
      }, version);
      await refresh();
    }} />;
}
