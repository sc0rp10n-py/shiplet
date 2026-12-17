import * as Menu from "@radix-ui/react-dropdown-menu";
import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

export const DropdownMenu = Menu.Root;
export const DropdownTrigger = Menu.Trigger;
export const DropdownLabel = ({ className, ...p }: ComponentProps<typeof Menu.Label>) => (
  <Menu.Label className={cn("px-2 py-1 text-xs text-muted", className)} {...p} />
);
export const DropdownSeparator = () => <Menu.Separator className="my-1 h-px bg-line" />;
export function DropdownContent({ className, ...p }: ComponentProps<typeof Menu.Content>) {
  return (
    <Menu.Portal>
      <Menu.Content
        align="end"
        sideOffset={6}
        className={cn("z-50 min-w-44 rounded-md border border-line-strong bg-surface p-1 shadow-md", className)}
        {...p}
      />
    </Menu.Portal>
  );
}
export const DropdownItem = ({ className, ...p }: ComponentProps<typeof Menu.Item>) => (
  <Menu.Item
    className={cn("flex cursor-default select-none items-center gap-2 rounded-sm px-2 py-1.5 text-[13px] outline-none data-[highlighted]:bg-subtle", className)}
    {...p}
  />
);
export const DropdownRadioGroup = Menu.RadioGroup;
export const DropdownRadioItem = ({ className, children, ...p }: ComponentProps<typeof Menu.RadioItem>) => (
  <Menu.RadioItem
    className={cn("relative flex cursor-default select-none items-center gap-2 rounded-sm py-1.5 pl-6 pr-2 text-[13px] outline-none data-[highlighted]:bg-subtle", className)}
    {...p}
  >
    <Menu.ItemIndicator className="absolute left-2 size-1.5 rounded-full bg-ink" />
    {children}
  </Menu.RadioItem>
);
