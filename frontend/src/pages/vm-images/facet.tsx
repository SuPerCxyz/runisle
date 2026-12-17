import { useId } from "react";
import { ChevronDown } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { usePreferences } from "@/lib/context";

export function Facet({ title, values, chosen, change, labels }: {
  title: string; values: string[]; chosen: string[]; change: (next: string[]) => void;
  labels?: Record<string, string>;
}) {
  const { t } = usePreferences();
  const id = useId();
  const label = chosen.length ? `${title} (${chosen.length})` : title;
  return <Popover>
    <PopoverTrigger asChild>
      <Button type="button" variant="outline" aria-label={label} title={label}
        className="group min-w-0 justify-between gap-2 border-input bg-transparent px-3 font-normal dark:bg-input/30 dark:hover:bg-input/50">
        <span className="truncate">{title}</span>
        {chosen.length > 0 && <span aria-hidden="true"
          className="inline-flex h-5 min-w-5 items-center justify-center rounded-full bg-primary/10 px-1 text-xs font-medium tabular-nums text-primary">
          {chosen.length}
        </span>}
        <ChevronDown aria-hidden="true" className="size-4 opacity-50 transition-transform group-data-[state=open]:rotate-180" />
      </Button>
    </PopoverTrigger>
    <PopoverContent align="start" collisionPadding={8} aria-label={title}
      className="max-h-[min(20rem,var(--radix-popover-content-available-height))] w-64 max-w-[calc(100vw-1rem)] overflow-y-auto p-3">
      <p className="mb-2 text-sm font-medium">{title}</p>
      <fieldset className="grid max-h-56 gap-1 overflow-y-auto pe-1" aria-label={title}>
        {values.length ? values.map((value, index) => {
          const optionId = `${id}-${index}`;
          const text = labels?.[value] ?? value;
          return <label key={value} htmlFor={optionId}
            className="flex min-h-8 min-w-0 cursor-pointer items-center gap-2 rounded-sm px-1 py-0.5 text-sm break-all hover:bg-accent/50">
            <Checkbox id={optionId} aria-label={text} checked={chosen.includes(value)}
              onCheckedChange={(checked) => change(checked === true ? [...chosen, value] : chosen.filter((item) => item !== value))} />
            <span className="min-w-0">{text}</span>
          </label>;
        }) : <p className="text-xs text-muted-foreground">{t("暂无可选值", "No values available")}</p>}
      </fieldset>
    </PopoverContent>
  </Popover>;
}
