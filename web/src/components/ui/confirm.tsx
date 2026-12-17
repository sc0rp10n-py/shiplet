import { useState, type ReactNode } from "react";
import { errorMessage } from "@/lib/api";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader,
  AlertDialogTitle, AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";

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
    <AlertDialog open={open} onOpenChange={change}>
      <AlertDialogTrigger asChild>{trigger}</AlertDialogTrigger>
      <AlertDialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-md">
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription asChild>
            <div>{description}</div>
          </AlertDialogDescription>
        </AlertDialogHeader>
        {children && <div className="flex flex-col gap-3">{children}</div>}
        {error && (
          <p role="alert" className="rounded-md bg-danger-bg px-2.5 py-1.5 text-sm text-danger">
            {error}
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={pending}>Cancel</AlertDialogCancel>
          {/* A plain Button, not AlertDialogAction: the dialog must stay open if the action fails. */}
          <Button variant={danger ? "destructive" : "default"} pending={pending} disabled={!canConfirm} onClick={run}>
            {confirmLabel}
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
