import type { InputAnswers, JobInput, Problem } from "../../api/types";

/** What the person has typed for each input, by name. Every value is text; a boolean is 'true' or 'false'. */
export type InputValues = Record<string, string>;

/** The form's starting point: each input's default, a boolean without one at false, anything else empty. */
export function defaultValues(inputs: JobInput[]): InputValues {
  return Object.fromEntries(
    inputs.map((input) => [
      input.name,
      input.default ?? (input.type === "boolean" ? "false" : ""),
    ]),
  );
}

/** The form for answers a schedule kept: those, and the defaults for any input the schedule has no answer for. */
export function valuesFromStored(
  inputs: JobInput[],
  stored: Record<string, string>,
): InputValues {
  const values = defaultValues(inputs);
  for (const input of inputs) {
    if (input.name in stored) values[input.name] = stored[input.name]!;
  }
  return values;
}

const wholeNumber = /^-?\d+$/;

/**
 * The answers as the API takes them: an integer as a number, a boolean as true or false, the rest as text. An empty
 * optional text is left out. A number the server would refuse stays text, so the server names it.
 */
export function answersOf(
  inputs: JobInput[],
  values: InputValues,
): InputAnswers {
  const answers: InputAnswers = {};
  for (const input of inputs) {
    const value = values[input.name] ?? "";
    if (input.type === "text" && value === "") continue;
    if (
      input.type === "integer" &&
      wholeNumber.test(value) &&
      Number.isSafeInteger(Number(value))
    )
      answers[input.name] = Number(value);
    else if (
      input.type === "boolean" &&
      (value === "true" || value === "false")
    )
      answers[input.name] = value === "true";
    else answers[input.name] = value;
  }
  return answers;
}

/** The titles of the required inputs that have no answer yet. */
export function missingRequired(
  inputs: JobInput[],
  values: InputValues,
): string[] {
  return inputs
    .filter(
      (input) => input.required && (values[input.name] ?? "").trim() === "",
    )
    .map((input) => input.title);
}

const namesAnInput = /^input "([a-z][a-z0-9_]*)" /;

/** Splits the server's problems into those that name an input (by input, without the name) and the others. */
export function inputProblems(
  inputs: JobInput[],
  problems: Problem[],
): { byInput: Record<string, string[]>; rest: Problem[] } {
  const byInput: Record<string, string[]> = {};
  const rest: Problem[] = [];
  for (const problem of problems) {
    const match = namesAnInput.exec(problem.message);
    if (match && inputs.some((input) => input.name === match[1])) {
      (byInput[match[1]!] ??= []).push(problem.message.slice(match[0].length));
    } else {
      rest.push(problem);
    }
  }
  return { byInput, rest };
}
