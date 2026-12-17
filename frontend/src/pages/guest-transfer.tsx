import { useId, useState, type FormEvent } from "react";
import { useMutation } from "@tanstack/react-query";
import { FileUp } from "lucide-react";
import { ErrorPanel } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ApiError, fileDigest, resource, type Operation } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

export const maxArtifactBytes = 8 * 1024 * 1024;

type Receipt = { artifact_id: string; size_bytes: number; sha256: string; expires_at: string };
type Plan = { upload_id: string; missing_chunks: { index: number }[] };
type Target = { path: string; sha256: string };
type Props = {
  path: string;
  project: string;
  version: number;
  directory: string;
  disabled: boolean;
  selected?: Target;
  onSaved: (name: string, operation: string) => Promise<void>;
};

export function useGuestDownload(path: string) {
  const { api } = useApi();
  return useMutation({
    mutationFn: async (name: string) => {
      const file = await api.write<Receipt>("POST", path + "/files/download", { path: name, max_bytes: maxArtifactBytes });
      await api.download(path + "/files" + resource("downloads", file.artifact_id), name.slice(name.lastIndexOf("/") + 1), undefined, file);
      return name;
    },
  });
}

export function GuestUpload({ path, project, version, directory, disabled, selected, onSaved }: Props) {
  const { api } = useApi();
  const { t } = usePreferences();
  const id = useId();
  const [open, setOpen] = useState(false);
  const [file, setFile] = useState<File>();
  const [name, setName] = useState("");
  const [target, setTarget] = useState<Target>();
  const [expectedVersion, setExpectedVersion] = useState(version);
  const [artifact, setArtifact] = useState<Receipt>();
  const [stage, setStage] = useState("");
  const destination = target?.path ?? (directory === "." ? name : directory + "/" + name);
  const oversized = !!file && file.size > maxArtifactBytes;
  const upload = useMutation({
    mutationFn: async (input: File) => {
      if (!target && (!name.trim() || name === "." || name === ".." || /[\\/]/.test(name))) {
        throw new ApiError(400, "INVALID_ARGUMENT", t("请填写单个文件名。", "Enter a single filename."));
      }
      let receipt = artifact;
      if (!receipt || new Date(receipt.expires_at).getTime() <= Date.now()) {
        setStage(t("正在校验文件", "Checking file"));
        const hash = await fileDigest(input);
        setStage(t("正在上传文件", "Uploading file"));
        const plan = await api.write<Plan>("POST", "/uploads", {
          project_id: project, chunks: [{ sha256: hash, size: input.size }],
        });
        if (plan.missing_chunks.length) await api.uploadChunk(plan.upload_id, input);
        receipt = await api.write<Receipt>("POST", resource("uploads", plan.upload_id) + "/complete", {});
        if (receipt.sha256 !== hash || receipt.size_bytes !== input.size) {
          throw new ApiError(422, "ARTIFACT_UNVERIFIED", t("上传文件的摘要或大小不一致。", "Upload digest or size mismatch."));
        }
        setArtifact(receipt);
      }
      setStage(t("正在写入 Guest", "Writing to Guest"));
      const op = await api.write<Operation>("POST", path + "/files/upload", {
        path: destination, artifact_id: receipt.artifact_id, expected_sha256: target?.sha256 ?? null,
      }, expectedVersion);
      if (op.state !== "succeeded") throw new ApiError(409, "GUEST_FILE_UNVERIFIED", t("Guest 尚未确认写入。", "Guest write is unverified."));
      return op;
    },
    onSuccess: async (op) => {
      await onSaved(destination, op.operation_id);
      setOpen(false);
      setArtifact(undefined);
      setFile(undefined);
    },
  });
  function changeOpen(next: boolean) {
    if (upload.isPending) return;
    setOpen(next);
    setFile(undefined);
    setArtifact(undefined);
    setTarget(undefined);
    setExpectedVersion(version);
    setName("");
    upload.reset();
  }
  function submit(event: FormEvent) {
    event.preventDefault();
    if (file && !oversized && !upload.isPending && !disabled) upload.mutate(file);
  }
  return <Dialog open={open} onOpenChange={changeOpen}>
    <DialogTrigger asChild><Button size="sm" variant="outline" disabled={disabled}>
      <FileUp aria-hidden />{t("上传文件", "Upload file")}
    </Button></DialogTrigger>
    <DialogContent className="max-h-[calc(100dvh-2rem)] overflow-y-auto">
      <DialogHeader>
        <DialogTitle>{t("上传文件", "Upload file")}</DialogTitle>
        <DialogDescription>{t("单个文件最多 8 MiB。文件先写入项目的私有对象存储，再由 Guest 校验后保存。",
          "Up to 8 MiB. Files go to private project storage before the Guest verifies and saves them.")}</DialogDescription>
      </DialogHeader>
      <form className="grid min-w-0 gap-4" onSubmit={submit}>
        <fieldset disabled={upload.isPending} className="grid min-w-0 gap-3">
          <Label htmlFor={id}>{t("选择本地文件", "Choose local file")}</Label>
          <Input type="file" id={id} required onChange={(event) => {
            const selectedFile = event.target.files?.[0];
            setFile(selectedFile);
            setName(selectedFile?.name ?? "");
            setArtifact(undefined);
            upload.reset();
          }} />
          {oversized && <p role="alert" className="text-sm text-destructive">{t("文件超过 8 MiB。", "File exceeds 8 MiB.")}</p>}
          {selected && <label className="flex min-w-0 items-start gap-2 break-all text-sm">
            <input type="checkbox" checked={!!target}
              onChange={(event) => setTarget(event.target.checked ? selected : undefined)} />
            {t("替换已读取的文件 ", "Replace the opened file ") + selected.path}
          </label>}
          {target ? <code className="min-w-0 break-all text-xs">SHA-256 {target.sha256}</code> : <>
            <Label htmlFor={id + "-name"}>{t("新文件名", "New filename")}</Label>
            <Input id={id + "-name"} value={name} onChange={(event) => setName(event.target.value)} required maxLength={255} />
          </>}
          <code className="break-all text-xs">/workspace/{destination}</code>
          <p className="text-sm text-muted-foreground">{target
            ? t("文件摘要或沙箱版本变化时会停止替换，请关闭窗口后重新读取。", "Replacement stops if the digest or sandbox version changes. Close and reopen the file.")
            : t("同名文件不会被覆盖。", "Existing files are preserved.")}</p>
        </fieldset>
        {upload.error && <ErrorPanel error={upload.error} />}
        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => changeOpen(false)} disabled={upload.isPending}>{t("取消", "Cancel")}</Button>
          <Button type="submit" disabled={upload.isPending || !file || oversized || disabled || !target && !name.trim()}>
            {upload.isPending ? stage : target ? t("替换文件", "Replace file") : t("上传并保存", "Upload and save")}
          </Button>
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>;
}
