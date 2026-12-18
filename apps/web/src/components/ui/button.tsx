"use client";

import { Button as AstryxButton } from "@astryxdesign/core";

import { cn } from "@/lib/utils";

type Variant = "primary" | "secondary" | "ghost" | "destructive";

export function Button({
  children,
  label,
  variant = "secondary",
  className,
  ...rest
}: {
  children?: React.ReactNode;
  label?: string;
  variant?: Variant;
  className?: string;
  isDisabled?: boolean;
  isLoading?: boolean;
  type?: "button" | "submit" | "reset";
  onClick?: React.MouseEventHandler<HTMLButtonElement>;
  title?: string;
  "data-testid"?: string;
  width?: string;
}) {
  return (
    <AstryxButton
      label={label ?? (typeof children === "string" ? children : "button")}
      variant={variant}
      className={cn("font-mono text-xs tracking-wide", className)}
      {...rest}
    >
      {children}
    </AstryxButton>
  );
}
