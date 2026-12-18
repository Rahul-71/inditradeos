"use client";

import { TextInput as AstryxTextInput } from "@astryxdesign/core";

export function TextInput({
  label,
  hideLabel = true,
  value,
  onChange,
  placeholder,
  type = "text",
  isDisabled,
  dataTestId,
  isRequired,
  description,
}: {
  label: string;
  hideLabel?: boolean;
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  type?: "text" | "password" | "email";
  isDisabled?: boolean;
  dataTestId?: string;
  isRequired?: boolean;
  description?: string;
}) {
  return (
    <AstryxTextInput
      label={label}
      isLabelHidden={hideLabel}
      value={value}
      onChange={(next) => onChange(next)}
      placeholder={placeholder}
      type={type}
      isDisabled={isDisabled}
      isRequired={isRequired}
      description={description}
      data-testid={dataTestId}
      className="font-mono text-sm"
    />
  );
}
