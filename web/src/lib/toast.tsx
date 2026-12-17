import { toast as sonner } from "sonner";

export { Toaster } from "@/components/ui/sonner";

/** Same call as before: toast("Saved.") or toast("Failed.", "error"). Errors stay a little longer. */
export function toast(text: string, tone: "ok" | "error" = "ok") {
  if (tone === "error") sonner.error(text, { duration: 8000 });
  else sonner.success(text, { duration: 4000 });
}
