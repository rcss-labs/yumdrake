import { describe, expect, it } from "vitest";
import type { JobStep } from "../../api/types";
import { stepFacts } from "./stepFacts";

const route53Step = (over: Partial<JobStep>): JobStep =>
  ({ name: "shift", use: "route53-record", max_parallel: 0, timeout: 0, ...over }) as JobStep;

describe("stepFacts for route53-record", () => {
  it.each([
    [
      "names the zone with its account, the record and its type, and the weight of each set identifier",
      { zone: "Z1", zone_account: "222222222222", record: "app.example.com", type: "A", weights: { blue: 0, green: 100 } },
      ["Zone: Z1 (account 222222222222)", "Record: app.example.com (A)", "Weights: blue 0, green 100"],
    ],
    [
      "leaves the account out when the zone is in the environment's account",
      { zone: "Z1", record: "app.example.com", type: "A", weights: { blue: 100 } },
      ["Zone: Z1", "Record: app.example.com (A)", "Weights: blue 100"],
    ],
  ] as [string, Partial<JobStep>, string[]][])("%s", (_name, overrides, expected) => {
    expect(stepFacts(route53Step(overrides))).toEqual(expected);
  });

  it("names the alias target, its zone and whether its health is evaluated", () => {
    const facts = stepFacts(
      route53Step({
        zone: "Z1",
        record: "app.example.com",
        type: "A",
        alias_target: { name: "green.elb.example.com", zone: "Z2", evaluate_target_health: true },
      }),
    );
    expect(facts).toContain("Alias target: green.elb.example.com, zone Z2, evaluate target health yes");
  });
});
