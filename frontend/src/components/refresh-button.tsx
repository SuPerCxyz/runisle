import { RefreshCw } from "lucide-react";
import { useIsFetching, useQueryClient } from "@tanstack/react-query";
import { Button } from "@/components/ui/button";
import { usePreferences } from "@/lib/context";

export function RefreshButton() {
  const client = useQueryClient();
  const { t } = usePreferences();
  const fetching = useIsFetching({ type: "active" }) > 0;
  const label = t("刷新当前页面", "Refresh page");
  return (
    <Button
      type="button"
      variant="outline"
      size="icon"
      title={label}
      aria-label={label}
      aria-busy={fetching || undefined}
      onClick={() => { void client.refetchQueries({ type: "active" }); }}
    >
      <RefreshCw aria-hidden="true" className={fetching ? "motion-safe:animate-spin" : ""} />
    </Button>
  );
}
