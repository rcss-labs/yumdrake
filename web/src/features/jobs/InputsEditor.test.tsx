import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import type { JobInput } from "../../api/types";
import { chooseOption, selectedValue } from "../../test/select";
import { InputsEditor } from "./InputsEditor";
import { defaultValues, type InputValues } from "./inputsModel";

const inputs: JobInput[] = [
  {
    name: "workers",
    type: "integer",
    title: "Number of workers",
    help: "How many to run",
    default: "4",
    min: 0,
    max: 20,
  },
  {
    name: "clear_cdn",
    type: "boolean",
    title: "Also clear the CDN",
    default: "false",
  },
  {
    name: "reason",
    type: "text",
    title: "Why",
    required: true,
    max_length: 200,
  },
  {
    name: "tier",
    type: "choice",
    title: "Size",
    options: ["small", "large"],
    default: "small",
  },
];

function Harness({
  problems = {},
  onValues,
}: {
  problems?: Record<string, string[]>;
  onValues?: (values: InputValues) => void;
}) {
  const [values, setValues] = useState<InputValues>(defaultValues(inputs));
  return (
    <InputsEditor
      inputs={inputs}
      values={values}
      problems={problems}
      onChange={(next) => {
        setValues(next);
        onValues?.(next);
      }}
    />
  );
}

describe("the inputs editor", () => {
  it("draws a control for each type, with its title, help and default", () => {
    render(<Harness />);
    expect(
      screen.getByRole("spinbutton", { name: "Number of workers" }),
    ).toHaveValue(4);
    expect(screen.getByText(/How many to run/)).toBeInTheDocument();
    expect(screen.getByText(/Default: 4/)).toBeInTheDocument();
    expect(
      screen.getByRole("checkbox", { name: "Also clear the CDN" }),
    ).not.toBeChecked();
    expect(screen.getByRole("textbox", { name: "Why" })).toHaveValue("");
    expect(screen.getByText(/Required/)).toBeInTheDocument();
    expect(selectedValue(screen.getByRole("combobox", { name: "Size" }))).toBe(
      "small",
    );
  });

  it("says the answers are not secret", () => {
    render(<Harness />);
    expect(screen.getByText(/not secret/i)).toBeInTheDocument();
  });

  it("hands every change up as text", async () => {
    let latest: InputValues = {};
    render(<Harness onValues={(values) => (latest = values)} />);
    await userEvent.clear(
      screen.getByRole("spinbutton", { name: "Number of workers" }),
    );
    await userEvent.type(
      screen.getByRole("spinbutton", { name: "Number of workers" }),
      "12",
    );
    await userEvent.click(
      screen.getByRole("checkbox", { name: "Also clear the CDN" }),
    );
    await userEvent.type(screen.getByRole("textbox", { name: "Why" }), "peak");
    await chooseOption(
      userEvent,
      screen.getByRole("combobox", { name: "Size" }),
      "large",
    );
    expect(latest).toEqual({
      workers: "12",
      clear_cdn: "true",
      reason: "peak",
      tier: "large",
    });
  });

  it("shows each problem at its own control", () => {
    render(
      <Harness
        problems={{
          reason: ["is required"],
          workers: ["is 21, must be between 0 and 20"],
        }}
      />,
    );
    expect(
      screen.getByRole("textbox", { name: "Why" }),
    ).toHaveAccessibleDescription(/is required/);
    expect(
      screen.getByRole("spinbutton", { name: "Number of workers" }),
    ).toHaveAccessibleDescription(/is 21, must be between 0 and 20/);
    expect(
      screen.getByRole("checkbox", { name: "Also clear the CDN" }),
    ).not.toHaveAccessibleDescription(/must be/);
  });

  it("draws nothing for a job without inputs", () => {
    const { container } = render(
      <InputsEditor
        inputs={[]}
        values={{}}
        problems={{}}
        onChange={() => {}}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });
});
