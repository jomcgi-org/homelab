import { Field } from "@astryxdesign/core/Field";
import { useId } from "react";
import "./native-selector.css";

// The Astryx Selector's popup and sheet both write inline positioning styles.
// Use its Field layout with the browser's picker under the site's style policy.
export function NativeSelector({
  label,
  value,
  options,
  onChange,
}: {
  label: string;
  value: string;
  options: ReadonlyArray<{ value: string; label: string }>;
  onChange: (value: string) => void;
}) {
  const id = useId();
  return (
    <Field label={label} inputID={id}>
      <select
        id={id}
        className="native-selector"
        value={value}
        onChange={(event) => onChange(event.target.value)}
      >
        {options.map((option) => (
          <option key={option.value} value={option.value}>
            {option.label}
          </option>
        ))}
      </select>
    </Field>
  );
}
