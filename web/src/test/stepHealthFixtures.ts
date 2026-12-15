import type { StepBreakdown, StepBreakdownBy, StepDay, StepGroupRow, StepRun, StepRuns, StepStats, StepTypeRow, StepTypes } from "../api/types";

/** The 14 days 2026-11-15 .. 2026-11-28 with the given failed and passed-on-retry counts by day index. */
export function stepDays(failed: Record<number, number> = {}, passed: Record<number, number> = {}): StepDay[] {
  return Array.from({ length: 14 }, (_, index) => ({
    date: new Date(Date.UTC(2026, 10, 15 + index)).toISOString().slice(0, 10),
    failed: failed[index] ?? 0,
    passed_on_retry: passed[index] ?? 0,
  }));
}

const quiet: StepStats = {
  attempts: 0,
  failed_attempts: 0,
  failure_rate: 0,
  retried: 0,
  passed_on_retry: 0,
  pass_on_retry_rate: null,
  median_seconds: null,
  p90_seconds: null,
  time_lost_seconds: 0,
  flaky: false,
};

/** Three step types, already in the server's order (time lost, most first). Only "verify" is flaky; "run-code" is not run per service. */
export const stepTypeRows: StepTypeRow[] = [
  {
    ...quiet,
    use: "verify",
    services: 2,
    jobs: 3,
    attempts: 40,
    failed_attempts: 8,
    failure_rate: 0.2,
    retried: 6,
    passed_on_retry: 5,
    pass_on_retry_rate: 5 / 6,
    median_seconds: 95,
    p90_seconds: 240,
    time_lost_seconds: 1860,
    flaky: true,
    daily: stepDays({ 9: 2, 13: 1 }, { 5: 3, 12: 2 }),
  },
  {
    ...quiet,
    use: "ecs-deploy",
    services: 1,
    jobs: 1,
    attempts: 30,
    failed_attempts: 3,
    failure_rate: 0.1,
    retried: 2,
    pass_on_retry_rate: 0,
    median_seconds: 300,
    p90_seconds: 420,
    time_lost_seconds: 900,
    daily: stepDays({ 3: 3 }),
  },
  {
    ...quiet,
    use: "run-code",
    services: 0,
    jobs: 2,
    attempts: 12,
    daily: stepDays(),
  },
];

export function stepTypesFixture(): StepTypes {
  return {
    from: "2026-11-15T00:00:00Z",
    to: "2026-11-28T12:00:00Z",
    types: stepTypeRows.map((row) => ({ ...row })),
    daily: stepDays({ 3: 3, 9: 2, 13: 1 }, { 5: 3, 12: 2 }),
  };
}

const group = (name: string, rest: Partial<StepGroupRow>): StepGroupRow => ({ ...quiet, name, last_failure_at: null, ...rest });

const groups: Record<string, Partial<Record<StepBreakdownBy, StepGroupRow[]>>> = {
  verify: {
    service: [
      group("backend-api", {
        attempts: 25, failed_attempts: 6, failure_rate: 0.24, retried: 5, passed_on_retry: 5, pass_on_retry_rate: 1,
        median_seconds: 100, p90_seconds: 250, time_lost_seconds: 1500, flaky: true, last_failure_at: "2026-11-28T10:00:00Z",
      }),
      group("worker", { attempts: 15, failed_attempts: 2, failure_rate: 2 / 15, retried: 1, pass_on_retry_rate: 0, median_seconds: 80, p90_seconds: 200, time_lost_seconds: 360, last_failure_at: "2026-11-20T10:00:00Z" }),
    ],
    job: [
      group("deploy-backends", { attempts: 30, failed_attempts: 7, failure_rate: 7 / 30, median_seconds: 100, p90_seconds: 250, time_lost_seconds: 1700, flaky: true, last_failure_at: "2026-11-28T10:00:00Z" }),
      group("hotfix", { attempts: 10, failed_attempts: 1, failure_rate: 0.1, median_seconds: 70, p90_seconds: 120, time_lost_seconds: 160, last_failure_at: "2026-11-21T10:00:00Z" }),
    ],
  },
  "ecs-deploy": {
    service: [group("worker", { attempts: 30, failed_attempts: 3, failure_rate: 0.1, retried: 2, pass_on_retry_rate: 0, median_seconds: 300, p90_seconds: 420, time_lost_seconds: 900, last_failure_at: "2026-11-18T10:00:00Z" })],
    job: [group("deploy-backends", { attempts: 30, failed_attempts: 3, failure_rate: 0.1, median_seconds: 300, p90_seconds: 420, time_lost_seconds: 900, last_failure_at: "2026-11-18T10:00:00Z" })],
  },
  "run-code": {
    service: [group("", { attempts: 12, median_seconds: null })],
    job: [group("deploy-backends", { attempts: 8 }), group("hotfix", { attempts: 4 })],
  },
};

export function stepBreakdownFixture(use: string, by: StepBreakdownBy): StepBreakdown {
  const summary = stepTypeRows.find((row) => row.use === use);
  return {
    from: "2026-11-15T00:00:00Z",
    to: "2026-11-28T12:00:00Z",
    use,
    by,
    summary: summary ? { ...summary } : { ...quiet, use, services: 0, jobs: 0, daily: stepDays() },
    groups: (groups[use]?.[by] ?? []).map((row) => ({ ...row })),
  };
}

const run = (rest: Partial<StepRun> & Pick<StepRun, "run_id" | "at" | "outcome">): StepRun => ({
  job: "deploy-backends",
  environment: "prod-eu",
  label: "prod",
  step: "smoke",
  service: "backend-api",
  try: 1,
  state: rest.outcome === "failed" ? "failed" : "succeeded",
  failure: "",
  duration_seconds: 90,
  retry: "",
  retry_run_id: null,
  ...rest,
});

/** One of each outcome and retry outcome, newest first, for verify. */
export const stepRuns: StepRun[] = [
  run({ run_id: 820, at: "2026-11-28T11:00:00Z", outcome: "passed", duration_seconds: 88 }),
  run({ run_id: 813, at: "2026-11-28T10:30:00Z", outcome: "passed", duration_seconds: 92, job: "hotfix" }),
  run({ run_id: 812, at: "2026-11-28T10:00:00Z", outcome: "failed", duration_seconds: 120, failure: "health check timed out", retry: "passed", retry_run_id: 813 }),
  run({ run_id: 805, at: "2026-11-27T09:00:00Z", outcome: "passed_on_retry", try: 2, duration_seconds: 150, retry: "passed_in_run" }),
  run({ run_id: 790, at: "2026-11-26T09:00:00Z", outcome: "failed", environment: "stg", label: "staging", failure: "HTTP 502", retry: "failed_again", retry_run_id: 791 }),
  run({ run_id: 770, at: "2026-11-25T09:00:00Z", outcome: "failed", environment: "stg", label: "staging", failure: "HTTP 500", retry: "changed", retry_run_id: 772 }),
  run({ run_id: 760, at: "2026-11-24T09:00:00Z", outcome: "failed", environment: "stg", label: "staging", failure: "HTTP 500", duration_seconds: null }),
  run({ run_id: 750, at: "2026-11-23T09:00:00Z", outcome: "passed", duration_seconds: 70 }),
];

export function stepRunsFixture(use: string): StepRuns {
  const runs = use === "verify" ? stepRuns.map((item) => ({ ...item })) : [];
  return {
    summary: {
      runs: runs.length,
      failed: runs.filter((item) => item.outcome === "failed").length,
      passed_on_retry: runs.filter((item) => item.outcome === "passed_on_retry").length,
      flaky: runs.some((item) => item.outcome === "passed_on_retry" || item.retry === "passed"),
      median_seconds: runs.length > 0 ? 90 : null,
      p90_seconds: runs.length > 0 ? 150 : null,
    },
    runs,
  };
}
