import { imageURL } from "@/lib/vm-images";
import { Link, Navigate, useParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useApi, usePreferences } from "@/lib/context";
import { resource } from "@/lib/api";
import type { CatalogImage } from "@/lib/environments";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Facts, PageHeading, Section, State } from "@/components/page";
import { PinnedArtifact, PlatformDetails } from "./catalog-artifact";
import { VmImageDetail } from "./vm-images/catalog";

export { ImageCatalog } from "./vm-images/list";

export function ImageDetail() {
  const { id = "" } = useParams();
  return id.startsWith("vmimg_") ? <VmImageDetail id={id} key={id} /> : <CatalogDetail id={id} />;
}

function CatalogDetail({ id }: { id: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const cache = useQueryClient();
  const path = resource("image-catalog", id);
  const query = useQuery({ queryKey: ["catalog-image", actor.tenant_id, id], queryFn: ({ signal }) => api.read<CatalogImage>(path, signal) });
  const revisionID = query.data?.current_template_revision_id;
  if (revisionID?.startsWith("vmimg_")) return <Navigate replace to={imageURL(revisionID)} />;
  return <div className="page">
    <Link to="/image-catalog" className="console-link w-fit">{t("镜像目录", "Image catalog")}</Link>
    <DataState query={query}>{(image) => <>
      <PageHeading title={image.name} description={t("预置或历史登记镜像，文件不由镜像服务管理，无法在此删除。", "Built-in or previously registered image. Its files are managed externally and cannot be deleted here.")} action={actor.role === "admin" && <ActionDialog
        trigger={image.catalog_status === "enabled" ? t("禁用镜像", "Disable image") : t("启用镜像", "Enable image")}
        title={t("变更镜像状态", "Change image status")} description={t("新计划使用最新目录状态。", "New plans use the current catalog status.")}
        version={image.version} refreshVersion={async () => (await query.refetch({ throwOnError: true })).data!.version}
        onSubmit={async (_, version) => {
          const saved = await api.write<CatalogImage>("PATCH", resource("image-catalog", image.image_id) + "/status", { catalog_status: image.catalog_status === "enabled" ? "disabled" : "enabled", reason: "Updated through the management console" }, version);
          cache.setQueryData(["catalog-image", actor.tenant_id, id], saved);
          await cache.invalidateQueries({ queryKey: ["image-catalog", actor.tenant_id] });
        }} /> } />
      {image.revisions.map((revision) => <Section key={revision.template_revision_id} title={t(`修订 ${revision.revision_number}`, `Revision ${revision.revision_number}`)}
        action={<State value={revision.verification_state} />}>
        <Facts items={[[t("修订 ID", "Revision ID"), revision.template_revision_id], [t("系统", "Operating system"), revision.platform.os], [t("架构", "Architecture"), revision.platform.architecture],
          [t("修订清单 SHA-256", "Revision manifest SHA-256"), <code className="break-all text-xs">{revision.manifest_sha256}</code>],
          [t("运行制品", "Runtime artifact"), revision.artifact.kind], [t("最后验证", "Last verified"), revision.verified_at ? date(revision.verified_at) : "—"],
          [t("目录状态", "Catalog status"), <State value={image.catalog_status} />]]} />
        <PlatformDetails platform={revision.platform} />
        <PinnedArtifact artifact={revision.artifact} />
        <div className="mt-4 grid gap-3 sm:grid-cols-2">
          <div><h3 className="font-medium">{t("声明能力", "Declared capabilities")}</h3><p className="break-words text-muted-foreground">{revision.declared_capabilities.join(", ") || "—"}</p></div>
          <div><h3 className="font-medium">{t("实测已安装工具", "Observed installed tools")}</h3>
            {revision.measured_tools.length ? <ul tabIndex={0} className="record-list">{revision.measured_tools.map((tool) => <li key={tool.executable_path} className="break-all">{tool.name} <code>{tool.version}</code> · {tool.executable_path}
              {tool.active_by_default && t(" · 默认", " · Default")}</li>)}</ul> : <p className="text-muted-foreground">{t("暂无工具观测", "No tool observations")}</p>}</div>
        </div>
      </Section>)}
    </>}</DataState>
  </div>;
}
