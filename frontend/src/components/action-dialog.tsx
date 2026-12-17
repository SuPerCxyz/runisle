import { LoaderCircle } from "lucide-react";
import { toast } from "sonner";
import { useId, useState, type FormEvent, type ReactNode } from "react";
import { ApiError } from "@/lib/api";
import { usePreferences } from "@/lib/context";
import { ErrorPanel } from "./page";
import { Button } from "./ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "./ui/dialog";
import { Input } from "./ui/input";
import { Label } from "./ui/label";

type ActionDialogProps = {
  trigger: ReactNode;
  title: string;
  description: string;
  name?: { label: string; initial?: string };
  fields?: ReactNode;
  onPrepare?: () => void;
  onDismiss?: () => void;
  reloadDraft?: boolean;
  disabled?: boolean;
  submitDisabled?: boolean;
  variant?: "default" | "outline" | "destructive";
  version?: number;
  refreshVersion?: () => Promise<number>;
  onSubmit: (name: string, version?: number) => Promise<void>;
};

export function ActionDialog({
  trigger, title, description, name, fields, onPrepare, onDismiss, reloadDraft, disabled, submitDisabled, variant = "default", version, refreshVersion, onSubmit,
}: ActionDialogProps) {
  const { t } = usePreferences();
  const inputID = useId();
  const [open, setOpen] = useState(false);
  const [value, setValue] = useState("");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<unknown>();
  const [refreshError, setRefreshError] = useState<unknown>();
  const [expectedVersion, setExpectedVersion] = useState<number>();
  const stale = error instanceof ApiError && error.code === "STALE_VERSION";

  function changeOpen(next: boolean) {
    if (pending) return;
    if (next) {
      onPrepare?.();
      setValue(name?.initial ?? "");
      setExpectedVersion(version);
      setError(undefined);
      setRefreshError(undefined);
    }
    if (!next) onDismiss?.();
    setOpen(next);
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending || stale || submitDisabled || (name && !value.trim())) return;
    setPending(true);
    setError(undefined);
    try {
      await onSubmit(value.trim(), expectedVersion);
      setOpen(false);
      onDismiss?.();
      toast.success(t("已提交", "Submitted"), { description: title });
    } catch (problem) {
      setError(problem);
    } finally {
      setPending(false);
    }
  }

  async function refresh() {
    if (!refreshVersion || pending) return;
    setPending(true);
    setRefreshError(undefined);
    try {
      setExpectedVersion(await refreshVersion());
      setError(undefined);
    } catch (problem) {
      setRefreshError(problem);
    } finally {
      setPending(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={changeOpen}>
      <DialogTrigger asChild>
        <Button type="button" variant={variant} disabled={disabled}>{trigger}</Button>
      </DialogTrigger>
      <DialogContent showCloseButton={!pending} className="max-h-[calc(100dvh-2rem)] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <form className="grid gap-4" onSubmit={submit}>
          <fieldset disabled={pending} className="grid min-w-0 gap-4">
            {name && <div className="grid gap-2">
              <Label htmlFor={inputID}>{name.label}</Label>
              <Input id={inputID} autoFocus value={value} onChange={(event) => setValue(event.target.value)} maxLength={256} required />
            </div>}
            {fields}
          </fieldset>
          {error !== undefined && (stale && reloadDraft ? <p className="text-sm text-destructive" role="alert">
            {t("配置已变化。刷新版本会重新载入已保存的配置并丢弃当前草稿。", "Settings changed. Refreshing reloads saved settings and discards this draft.")}
          </p> : <ErrorPanel error={error} />)}
          {refreshError !== undefined && <ErrorPanel error={refreshError} />}
          {stale && refreshVersion && <Button type="button" variant="outline" onClick={() => void refresh()} disabled={pending}>
            {t("刷新版本", "Refresh version")}
          </Button>}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => changeOpen(false)} disabled={pending}>{t("取消", "Cancel")}</Button>
            <Button type="submit" variant={variant === "destructive" ? variant : "default"} disabled={pending || stale || submitDisabled || Boolean(name && !value.trim())}>
              {pending && <LoaderCircle className="motion-safe:animate-spin" />}{pending ? t("处理中", "Submitting") : title}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
