"use client";

import { Switch as AstryxSwitch } from "@astryxdesign/core";

export function Switch({
  label,
  checked,
  onChange,
  isDisabled,
}: {
  label: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  isDisabled?: boolean;
}) {
  return (
    <AstryxSwitch
      label={label}
      value={checked}
      onChange={(next) => onChange(next)}
      isDisabled={isDisabled}
    />
  );
}
