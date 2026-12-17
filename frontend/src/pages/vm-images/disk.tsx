import { useState } from "react";
import { RefreshCw } from "lucide-react";
import { Choice, ChoiceItem } from "@/components/choice";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { usePreferences } from "@/lib/context";
import { MiB, type ImportOptions } from "@/lib/vm-images";
import { ImageField } from "./fields";

export function useDiskMinimum(reset?: () => void, diskSize?: number) {
  const { t } = usePreferences();
  const [unit, setUnit] = useState("MiB");
  const factor = unit === "MiB" ? MiB : 1024 * MiB;
  const [amount, setAmount] = useState<string>();
  const importing = diskSize !== undefined;
  const value = amount ?? (diskSize ? String(diskSize / factor) : "");
  const bytes = value === "" ? diskSize : Number(value) * factor;
  const valid = bytes === undefined || (Number.isSafeInteger(bytes) && bytes >= (importing ? 16 * MiB : 1) && bytes <= (diskSize ?? 8192 * MiB));
  const fields = <div className="grid min-w-0 gap-2">
    <div className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-end gap-2">
      <ImageField label={t("最小系统盘", "Minimum system disk")}>
        <Input type="number" inputMode="decimal" step="any" value={value}
          placeholder={importing ? t("默认使用根盘实际大小", "Defaults to disk size") : t("不限", "No minimum")}
          onChange={(e) => { setAmount(e.target.value); reset?.(); }} />
      </ImageField>
      <Choice value={unit} aria-label={t("容量单位", "Size unit")} onValueChange={(next) => {
        if (amount && bytes !== undefined) setAmount(String(bytes / (next === "MiB" ? MiB : 1024 * MiB)));
        setUnit(next);
      }}><ChoiceItem>MiB</ChoiceItem><ChoiceItem>GiB</ChoiceItem></Choice>
    </div>
    <p className="text-xs text-muted-foreground">{importing ?
      t("仅作本次根盘导入门槛，留空按文件实际大小。不会扩容或更改工作盘。", "Import threshold only. Blank uses the actual file size. No resizing or changes to the workspace disk.") :
      t("按实测系统盘大小筛选，不会扩容。", "Filter by actual disk size. This does not resize the disk.")}</p>
    {!valid && (!importing || diskSize > 0) && <p role="alert" className="text-sm text-destructive">{importing ?
      t("请输入至少 16 MiB 且不超过根盘大小的整字节容量。", "Enter a whole-byte size of at least 16 MiB and no larger than the disk.") :
      t("请输入 1 字节至 8 GiB 的整字节容量。", "Enter a whole-byte size between 1 byte and 8 GiB.")}</p>}
  </div>;
  return { fields, valid, bytes };
}

export function formatSize(value: number) {
  return Number((value / MiB).toFixed(3)) + " MiB";
}

export function Capacity({ size, reserved, options, blocked, refresh, pending }: {
  size: number; reserved?: number; options?: ImportOptions; blocked?: string; refresh: () => void; pending: boolean;
}) {
  const { t } = usePreferences();
  return <div className="grid min-w-0 gap-2 rounded-lg bg-muted/50 p-3 text-sm" role="status">
    <div className="flex items-center justify-between gap-2">
      <strong className={blocked ? "text-destructive" : "font-medium"}>{blocked ?? t("容量满足导入要求", "Capacity check passed")}</strong>
      <Button variant="ghost" size="icon" type="button" disabled={pending} onClick={refresh} aria-label={t("刷新可用容量", "Refresh capacity")}>
        <RefreshCw className={pending ? "motion-safe:animate-spin" : ""} />
      </Button>
    </div>
    <dl className="grid min-w-0 gap-2 tabular-nums sm:grid-cols-3">
      {[[t("实际根盘", "Disk size"), size], [t("需要预留", "Required"), reserved],
        [t("当前可预留", "Available"), options?.reservation_available_bytes]].map(([label, bytes]) =>
        <div key={label} className="flex flex-wrap justify-between gap-1 sm:grid">
          <dt className="text-muted-foreground">{label}</dt>
          <dd title={typeof bytes === "number" ? bytes + " B" : undefined}>{typeof bytes === "number" ? formatSize(bytes) : "—"}</dd>
        </div>)}
    </dl>
  </div>;
}
