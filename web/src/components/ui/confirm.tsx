import * as AlertDialog from "@radix-ui/react-alert-dialog";
import { useState, type ReactNode } from "react";
import { errorMessage } from "@/lib/api";
import { Button } from "./button";

interface Props {
  trigger: ReactNode;
  title: string;
  description: ReactNode;
  confirmLabel: string;
  danger?: boolean;
  /** Extra content, such as a typed confirmation or a checkbox. */
  children?: ReactNode;
  /** Keeps the confirm button disabled until true. */
  canConfirm?: boolean;
  onConfirm: () => Promise<unknown> | unknown;
  onOpenChange?: (open: boolean) => void;
}

/** Every destructive or surprising action goes through this. Stays open and shows the error if the action fails. */
export function Confirm({ trigger, title, description, confirmLabel, danger, children, canConfirm = true, onConfirm, onOpenChange }: Props) {
  const [open, setOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");

  const change = (o: boolean) => {
    if (pending) return;
    setOpen(o);
    setError("");
    onOpenChange?.(o);
  };

  async function run() {
    setPending(true);
    setError("");
    try {
      await onConfirm();
      setOpen(false);
      onOpenChange?.(false);
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setPending(false);
    }
  }

  return (
    <AlertDialog.Root open={open} onOpenChange={change}>
      <AlertDialog.Trigger asChild>{trigger}</AlertDialog.Trigger>
      <AlertDialog.Portal>
        <AlertDialog.Overlay className="fixed inset-0 z-40 bg-black/50" />
        <AlertDialog.Content className="fixed left-1/2 top-1/2 z-50 max-h-[90dvh] w-[calc(100vw-1.5rem)] max-w-md -translate-x-1/2 -translate-y-1/2 overflow-y-auto rounded-lg border border-line-strong bg-surface p-4 shadow-lg">
          <AlertDialog.Title className="text-base font-semibold">{title}</AlertDialog.Title>
          <AlertDialog.Description asChild>
            <div className="mt-2 text-[13px] text-muted">{description}</div>
          </AlertDialog.Description>
          {children && <div className="mt-3 flex flex-col gap-3">{children}</div>}
          {error && (
            <p role="alert" className="mt-3 rounded-md bg-danger-bg px-2.5 py-1.5 text-[13px] text-danger">
              {error}
            </p>
          )}
          <div className="mt-4 flex justify-end gap-2">
            <AlertDialog.Cancel asChild>
              <Button disabled={pending}>Cancel</Button>
            </AlertDialog.Cancel>
            <Button variant={danger ? "danger" : "primary"} pending={pending} disabled={!canConfirm} onClick={run}>
              {confirmLabel}
            </Button>
          </div>
        </AlertDialog.Content>
      </AlertDialog.Portal>
    </AlertDialog.Root>
  );
}
