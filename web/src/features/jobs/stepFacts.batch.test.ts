import { describe, expect, it } from "vitest";
import type { JobStep } from "../../api/types";
import { stepFacts } from "./stepFacts";

const base = { use: "ecs-deploy", group: "backend", max_parallel: 0, timeout: 0, needs: [], line: 1 };
const minute = 60 * 1e9;

function step(overrides: Partial<JobStep>): JobStep {
  return { ...base, name: "roll", ...overrides } as JobStep;
}

describe("the batch fact on a step", () => {
  it("says the batch size and the wait between batches", () => {
    const facts = stepFacts(step({ batch: { size: 2, wait: 2 * minute } }));
    expect(facts).toContain("In batches of 2, waiting 2 minutes between batches");
  });

  it.each([
    ["omits the wait when the batch waits nothing", { batch: { size: 2, wait: 0 } }, "waiting", "In batches of 2"],
    ["shows nothing for a step without a batch", {}, "In batches", undefined],
  ] as [string, Partial<JobStep>, string, string | undefined][])("%s", (_name, overrides, absent, present) => {
    const facts = stepFacts(step(overrides));
    if (present) expect(facts).toContain(present);
    expect(facts.some((fact) => fact.includes(absent))).toBe(false);
  });
});
