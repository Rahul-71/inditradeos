"use client";

import { useState } from "react";

import { cn } from "@/lib/utils";

export interface TabItem {
  value: string;
  label: React.ReactNode;
}

export function Tabs({
  items,
  defaultValue,
  children,
  className,
}: {
  items: TabItem[];
  defaultValue?: string;
  children: (active: string) => React.ReactNode;
  className?: string;
}) {
  const [active, setActive] = useState(defaultValue ?? items[0]?.value ?? "");
  return (
    <div className={cn("flex min-h-0 flex-col", className)}>
      <div role="tablist" className="inline-flex h-8 w-fit items-center gap-1 rounded-md bg-muted p-1">
        {items.map((item) => (
          <button
            key={item.value}
            role="tab"
            type="button"
            aria-selected={active === item.value}
            onClick={() => setActive(item.value)}
            className={cn(
              "rounded-sm px-2.5 py-0.5 text-xs font-medium transition-colors",
              active === item.value
                ? "bg-background text-foreground shadow-sm"
                : "text-muted-foreground hover:text-foreground",
            )}
          >
            {item.label}
          </button>
        ))}
      </div>
      <div className="mt-2 min-h-0 flex-1">{children(active)}</div>
    </div>
  );
}
