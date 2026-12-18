"use client";

import { Badge as AstryxBadge } from "@astryxdesign/core";

type Variant = "neutral" | "info" | "success" | "warning" | "error" | "blue";

export function Badge({
  children,
  variant = "neutral",
  className,
}: {
  children: React.ReactNode;
  variant?: Variant;
  className?: string;
}) {
  return <AstryxBadge variant={variant} label={children} className={className} />;
}
