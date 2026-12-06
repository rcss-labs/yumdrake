import type { JobInput } from "../../api/types";
import { Card, Checkbox, Field, Select, TextInput } from "../../ui";
import type { InputValues } from "./inputsModel";
import "./run-tab.css";

interface InputsEditorProps {
  inputs: JobInput[];
  /** The job's own heading for the block; "Inputs" when it gives none. */
  title?: string;
  values: InputValues;
  /** The server's problems by input name, without the input's name in front. */
  problems: Record<string, string[]>;
  onChange(values: InputValues): void;
  disabled?: boolean;
}

const hintOf = (input: JobInput): string =>
  [
    input.help,
    input.default !== undefined && input.default !== ""
      ? `Default: ${input.default}.`
      : "",
    input.required ? "Required." : "",
  ]
    .filter(Boolean)
    .join(" ");

/** The job's questions, one control per input, drawn before the groups. Draws nothing for a job that asks none. */
export function InputsEditor({
  inputs,
  title,
  values,
  problems,
  onChange,
  disabled = false,
}: InputsEditorProps) {
  if (inputs.length === 0) return null;
  const set = (name: string, value: string) =>
    onChange({ ...values, [name]: value });
  return (
    <Card className="run-card run-inputs">
      <h2>{title || "Inputs"}</h2>
      <p className="job-sub">
        The answers are not secret: they are kept with the run and shown to the
        people who approve it.
      </p>
      {inputs.map((input) => {
        const error = (problems[input.name] ?? []).join(". ") || undefined;
        const value = values[input.name] ?? "";
        switch (input.type) {
          case "boolean":
            return (
              <div key={input.name} className="run-input">
                <Checkbox
                  label={input.title}
                  checked={value === "true"}
                  disabled={disabled}
                  onChange={(event) =>
                    set(input.name, event.target.checked ? "true" : "false")
                  }
                />
                {hintOf(input) && (
                  <p className="ui-field-hint">{hintOf(input)}</p>
                )}
                {error && (
                  <p className="ui-field-error" role="alert">
                    {error}
                  </p>
                )}
              </div>
            );
          case "choice":
            return (
              <Field
                key={input.name}
                label={input.title}
                hint={hintOf(input) || undefined}
                error={error}
              >
                <Select
                  value={value}
                  disabled={disabled}
                  onChange={(event) => set(input.name, event.target.value)}
                >
                  {(input.options ?? []).map((option) => (
                    <option key={option} value={option}>
                      {option}
                    </option>
                  ))}
                </Select>
              </Field>
            );
          case "integer":
            return (
              <Field
                key={input.name}
                label={input.title}
                hint={hintOf(input) || undefined}
                error={error}
              >
                <TextInput
                  type="number"
                  inputMode="numeric"
                  min={input.min}
                  max={input.max}
                  step={1}
                  value={value}
                  disabled={disabled}
                  onChange={(event) => set(input.name, event.target.value)}
                />
              </Field>
            );
          default:
            return (
              <Field
                key={input.name}
                label={input.title}
                hint={hintOf(input) || undefined}
                error={error}
              >
                <TextInput
                  autoComplete="off"
                  maxLength={input.max_length}
                  value={value}
                  disabled={disabled}
                  onChange={(event) => set(input.name, event.target.value)}
                />
              </Field>
            );
        }
      })}
    </Card>
  );
}
