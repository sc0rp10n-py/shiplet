import {
  flexRender, getCoreRowModel, getFilteredRowModel, getPaginationRowModel, getSortedRowModel, useReactTable,
  type Column, type ColumnDef, type SortingState,
} from "@tanstack/react-table";
import { ArrowDown, ArrowUp, ChevronsUpDown, Search } from "lucide-react";
import { useState, type KeyboardEvent, type MouseEvent, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { cn } from "@/lib/utils";

declare module "@tanstack/react-table" {
  // Lets a column carry classes for its header and cells, for example { className: "w-24 text-right" }.
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  interface ColumnMeta<TData, TValue> {
    className?: string;
  }
}

export interface DataTableProps<TData> {
  /**
   * Write columns as plain objects and annotate them: `const columns: ColumnDef<Row>[] = [{ accessorKey: "name", ... }]`.
   * Do not use createColumnHelper here, its column types do not fit this array.
   */
  columns: ColumnDef<TData>[];
  data: TData[];
  /** Shows skeleton rows instead of data. */
  loading?: boolean;
  /** Shown when there are no rows (not while loading, and not when a search matches nothing). */
  empty?: ReactNode;
  /** Shows a search box above the table with this placeholder. It filters on every column that has an accessor. */
  searchPlaceholder?: string;
  /** Extra controls on the right of the search box, such as an "Add" button. */
  toolbar?: ReactNode;
  initialSorting?: SortingState;
  /** Rows per page. The pager only appears when there are more rows than this. Default 25. */
  pageSize?: number;
  /** Makes the whole row clickable and focusable (Enter works too). Clicks on links, buttons and inputs inside the row are left alone. */
  onRowClick?: (row: TData) => void;
  getRowId?: (row: TData, index: number) => string;
  /** Accessible name for the table. */
  label?: string;
  className?: string;
}

/** Header content for a sortable column: `header: ({ column }) => <SortableHeader column={column} title="Name" />`. */
export function SortableHeader<TData, TValue>({ column, title, className }: { column: Column<TData, TValue>; title: string; className?: string }) {
  const sorted = column.getIsSorted();
  const Icon = sorted === "asc" ? ArrowUp : sorted === "desc" ? ArrowDown : ChevronsUpDown;
  return (
    <Button variant="ghost" size="sm" className={cn("-ml-3 h-8 data-[sorted=true]:text-foreground", className)} data-sorted={sorted !== false} onClick={() => column.toggleSorting(sorted === "asc")}>
      {title}
      <Icon className={cn("size-3.5", !sorted && "text-muted-foreground")} aria-hidden />
    </Button>
  );
}

const interactive = "a,button,input,select,textarea,label,[role='button'],[role='menuitem'],[data-no-row-click]";

export function DataTable<TData>({
  columns, data, loading, empty, searchPlaceholder, toolbar, initialSorting = [], pageSize = 25, onRowClick, getRowId, label, className,
}: DataTableProps<TData>) {
  const [sorting, setSorting] = useState<SortingState>(initialSorting);
  const [filter, setFilter] = useState("");
  // TanStack Table cannot be memoized by the React Compiler lint. That only skips an optimization.
  // eslint-disable-next-line react-hooks/incompatible-library
  const table = useReactTable({
    columns,
    data,
    getRowId,
    state: { sorting, globalFilter: filter },
    onSortingChange: setSorting,
    onGlobalFilterChange: setFilter,
    globalFilterFn: "includesString",
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    getPaginationRowModel: getPaginationRowModel(),
    initialState: { pagination: { pageSize } },
    autoResetPageIndex: true,
  });

  const rows = table.getRowModel().rows;
  const total = table.getFilteredRowModel().rows.length;
  const pages = table.getPageCount();
  const pageIndex = table.getState().pagination.pageIndex;
  const showEmpty = !loading && data.length === 0;
  const noMatch = !loading && data.length > 0 && rows.length === 0;

  const clickRow = (e: MouseEvent<HTMLTableRowElement>, row: TData) => {
    if (!onRowClick || (e.target as HTMLElement).closest(interactive)) return;
    onRowClick(row);
  };
  const keyRow = (e: KeyboardEvent<HTMLTableRowElement>, row: TData) => {
    if (onRowClick && e.key === "Enter" && e.target === e.currentTarget) onRowClick(row);
  };

  return (
    <div className={cn("flex flex-col gap-3", className)}>
      {(searchPlaceholder || toolbar) && (
        <div className="flex flex-wrap items-center gap-2">
          {searchPlaceholder && (
            <div className="relative w-full max-w-xs">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden />
              <Input
                type="search"
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
                placeholder={searchPlaceholder}
                aria-label={searchPlaceholder}
                className="h-8 pl-8"
              />
            </div>
          )}
          {toolbar && <div className="ml-auto flex items-center gap-2">{toolbar}</div>}
        </div>
      )}

      {showEmpty && empty ? (
        empty
      ) : (
        <div className="overflow-hidden rounded-lg border">
          <Table aria-label={label} aria-busy={loading || undefined}>
            <TableHeader>
              {table.getHeaderGroups().map((hg) => (
                <TableRow key={hg.id} className="hover:bg-transparent">
                  {hg.headers.map((h) => {
                    const sorted = h.column.getIsSorted();
                    return (
                      <TableHead
                        key={h.id}
                        className={cn("bg-muted/40", h.column.columnDef.meta?.className)}
                        aria-sort={sorted === "asc" ? "ascending" : sorted === "desc" ? "descending" : h.column.getCanSort() ? "none" : undefined}
                      >
                        {h.isPlaceholder ? null : flexRender(h.column.columnDef.header, h.getContext())}
                      </TableHead>
                    );
                  })}
                </TableRow>
              ))}
            </TableHeader>
            <TableBody>
              {loading ? (
                Array.from({ length: 5 }, (_, i) => (
                  <TableRow key={i} className="hover:bg-transparent">
                    {table.getVisibleLeafColumns().map((c) => (
                      <TableCell key={c.id}>
                        <Skeleton className="h-4 w-full max-w-40" />
                      </TableCell>
                    ))}
                  </TableRow>
                ))
              ) : rows.length === 0 ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={columns.length} className="h-24 text-center text-muted-foreground">
                    {noMatch ? "Nothing matches your search." : "No results."}
                  </TableCell>
                </TableRow>
              ) : (
                rows.map((row) => (
                  <TableRow
                    key={row.id}
                    className={cn(onRowClick && "cursor-pointer")}
                    tabIndex={onRowClick ? 0 : undefined}
                    onClick={onRowClick ? (e) => clickRow(e, row.original) : undefined}
                    onKeyDown={onRowClick ? (e) => keyRow(e, row.original) : undefined}
                  >
                    {row.getVisibleCells().map((cell) => (
                      <TableCell key={cell.id} className={cell.column.columnDef.meta?.className}>
                        {flexRender(cell.column.columnDef.cell, cell.getContext())}
                      </TableCell>
                    ))}
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </div>
      )}

      {!loading && pages > 1 && (
        <div className="flex items-center justify-between gap-2 text-sm text-muted-foreground">
          <span aria-live="polite">
            Page {pageIndex + 1} of {pages} · {total} rows
          </span>
          <div className="flex gap-2">
            <Button variant="outline" size="sm" onClick={() => table.previousPage()} disabled={!table.getCanPreviousPage()}>
              Previous
            </Button>
            <Button variant="outline" size="sm" onClick={() => table.nextPage()} disabled={!table.getCanNextPage()}>
              Next
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}
