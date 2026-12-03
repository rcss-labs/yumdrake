import { describe, expect, it } from "vitest";
import type { PlanStep, RunLeg } from "../../api/types";
import { intendedOperation } from "./Reconcile";
import { describeStep } from "./planModel";

describe("events-rule in the plan", () => {
  const rules = [
    { name: "nightly-report", state: "ENABLED", schedule: "cron(0 2 * * ? *)" },
    { name: "on-upload", state: "ENABLED" },
    { name: "paused-by-hand", state: "DISABLED", schedule: "rate(1 day)" },
    { name: "paused-by-us", state: "DISABLED", schedule: "rate(1 day)", resume: true },
  ];
  const step = (over: Partial<PlanStep>): PlanStep => ({ name: "s", use: "events-rule", bus: "default", rules, ...over });

  it("words a disable with what happens to each rule, the managed rules and that Restore does not cover it", () => {
    const words = describeStep(step({ do: "disable", managed_rules: ["aws-managed"], unsupported_rules: [{ name: "trail", state: "ENABLED_WITH_ALL_CLOUDTRAIL_MANAGEMENT_EVENTS" }] }));
    expect(words.headline).toBe("Disable 4 EventBridge rules on bus default");
    expect(words.details).toEqual([
      "nightly-report, enabled, cron(0 2 * * ? *): will be disabled and tagged yumdrake:resume",
      "on-upload, enabled, event pattern: will be disabled and tagged yumdrake:resume",
      "paused-by-hand, disabled, rate(1 day): left as it is",
      "paused-by-us, disabled, rate(1 day): left as it is (Yumdrake disabled it earlier)",
      "Left alone because an AWS service manages them: aws-managed",
      "trail is in state ENABLED_WITH_ALL_CLOUDTRAIL_MANAGEMENT_EVENTS: left alone, its state cannot be put back by enabling it",
      "Not covered by Restore; a job with do: enable switches the rules back on.",
    ]);
  });

  it("words an enable: only the rules Yumdrake disabled are switched on", () => {
    const words = describeStep(step({ do: "enable", bus: "custom-bus" }));
    expect(words.headline).toBe("Enable 4 EventBridge rules on bus custom-bus");
    expect(words.details).toContain("paused-by-us, disabled, rate(1 day): will be enabled and its tag removed");
    expect(words.details).toContain("paused-by-hand, disabled, rate(1 day): left as it is (not disabled by Yumdrake)");
    expect(words.details).toContain("nightly-report, enabled, cron(0 2 * * ? *): left as it is");
  });

  it("words the unknown outcome of a leg", () => {
    expect(intendedOperation({ service: "cron", version: "", step: "s" } as RunLeg, "events-rule")).toBe(
      "Disable or enable the EventBridge rules of cron (check the rules' state and their yumdrake:resume tag in the EventBridge console)",
    );
  });
});
