import { describe, expect, it } from "vitest";
import type { JobInput } from "../../api/types";
import {
  answersOf,
  defaultValues,
  inputProblems,
  missingRequired,
  valuesFromStored,
} from "./inputsModel";

const inputs: JobInput[] = [
  {
    name: "workers",
    type: "integer",
    title: "Number of workers",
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
    title: "tier",
    options: ["small", "large"],
    default: "small",
  },
  { name: "note", type: "text", title: "note" },
];

describe("the answers to a job’s inputs", () => {
  it("start at the defaults, a boolean without one at false and the rest empty", () => {
    expect(defaultValues(inputs)).toEqual({
      workers: "4",
      clear_cdn: "false",
      reason: "",
      tier: "small",
      note: "",
    });
    expect(
      defaultValues([{ name: "on", type: "boolean", title: "on" }]),
    ).toEqual({ on: "false" });
  });

  it("are sent typed: a number, a boolean and text, an emptied optional text as the empty text", () => {
    expect(
      answersOf(inputs, {
        workers: "8",
        clear_cdn: "true",
        reason: "peak",
        tier: "large",
        note: "",
      }),
    ).toEqual({
      workers: 8,
      clear_cdn: true,
      reason: "peak",
      tier: "large",
      note: "",
    });
  });

  it("keep an integer the server should refuse as text, so the server names it", () => {
    expect(
      answersOf(inputs, {
        workers: "many",
        clear_cdn: "false",
        reason: "r",
        tier: "small",
        note: "",
      }).workers,
    ).toBe("many");
    expect(
      answersOf(inputs, {
        workers: "2.5",
        clear_cdn: "false",
        reason: "r",
        tier: "small",
        note: "",
      }).workers,
    ).toBe("2.5");
  });

  it("name the required inputs that are still empty", () => {
    expect(missingRequired(inputs, defaultValues(inputs))).toEqual(["Why"]);
    // The server does not trim, so neither does the form: spaces are an answer.
    expect(
      missingRequired(inputs, { ...defaultValues(inputs), reason: "  " }),
    ).toEqual([]);
    expect(
      missingRequired(inputs, { ...defaultValues(inputs), reason: "x" }),
    ).toEqual([]);
  });

  it("fill a form from the answers a schedule kept, the defaults for the rest", () => {
    expect(
      valuesFromStored(inputs, { workers: "9", reason: "nightly" }),
    ).toEqual({
      workers: "9",
      clear_cdn: "false",
      reason: "nightly",
      tier: "small",
      note: "",
    });
  });

  it("sort the server’s problems to the input they name and leave the rest", () => {
    const problems = [
      {
        file: "",
        line: 0,
        message: 'input "workers" is 21, must be between 0 and 20',
      },
      { file: "", line: 0, message: 'input "reason" is required' },
      {
        file: "",
        line: 0,
        message: 'input "workers" must be a whole number, found "x"',
      },
      {
        file: "jobs/a.yaml",
        line: 3,
        message: 'service "s1" has no block for environment "e"',
      },
    ];
    const sorted = inputProblems(inputs, problems);
    expect(sorted.byInput).toEqual({
      workers: [
        "is 21, must be between 0 and 20",
        'must be a whole number, found "x"',
      ],
      reason: ["is required"],
    });
    expect(sorted.rest).toEqual([problems[3]]);
  });
});
