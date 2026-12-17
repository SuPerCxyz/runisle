import { flexRender, getCoreRowModel, useReactTable, type ColumnDef } from "@tanstack/react-table";
import { ChevronLeft, ChevronRight } from "lucide-react";
import { usePreferences } from "@/lib/context";
import { Button } from "./ui/button";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "./ui/table";

export function DataTable<T>({ data, columns, label }: {
  data: T[]; columns: ColumnDef<T>[]; label: string;
}) {
  const table = useReactTable({ data, columns, getCoreRowModel: getCoreRowModel(), manualPagination: true });
  return (
    <div className="min-w-0 overflow-hidden rounded-md border">
    <Table aria-label={label}>
      <TableHeader>
        {table.getHeaderGroups().map((group) => (
          <TableRow className="group/row" key={group.id}>
            {group.headers.map((header) => (
              <TableHead key={header.id} scope="col" className="text-muted-foreground">
                {header.isPlaceholder ? null : flexRender(header.column.columnDef.header, header.getContext())}
              </TableHead>
            ))}
          </TableRow>
        ))}
      </TableHeader>
      <TableBody>
        {table.getRowModel().rows.map((row) => (
          <TableRow className="group/row" key={row.id}>
            {row.getVisibleCells().map((cell) => (
              <TableCell key={cell.id}>
                {flexRender(cell.column.columnDef.cell, cell.getContext())}
              </TableCell>
            ))}
          </TableRow>
        ))}
      </TableBody>
    </Table>
    </div>
  );
}

export function Pager({ page, next, onBack, onNext }: {
  page: number; next: string | null; onBack: () => void; onNext: (cursor: string) => void;
}) {
  const { t } = usePreferences();
  if (page === 1 && !next) return null;
  return (
    <nav className="flex items-center justify-end gap-2 px-1 pt-2" aria-label={t("分页", "Pagination")}>
      <Button variant="outline" className="size-8 p-0" disabled={page === 1} onClick={onBack}>
        <span className="sr-only">{t("上一页", "Previous")}</span><ChevronLeft />
      </Button>
      <span className="inline-flex h-8 min-w-8 items-center justify-center rounded-md bg-primary px-2 text-sm font-medium text-primary-foreground tabular-nums" aria-current="page">{page}</span>
      <Button variant="outline" className="size-8 p-0" disabled={!next} onClick={() => next && onNext(next)}>
        <span className="sr-only">{t("下一页", "Next")}</span><ChevronRight />
      </Button>
    </nav>
  );
}
