import { keepPreviousData } from "@tanstack/react-query";
import { useApiGet } from "../../api/hooks";
import type { StepBreakdown, StepBreakdownBy, StepRuns, StepTypes } from "../../api/types";

/** The filters of the step health page: label and environment are "" for any; days is 7, 14 or 30. */
export interface StepHealthScope {
  label: string;
  environment: string;
  days: number;
}

function scopeParams(scope: StepHealthScope): URLSearchParams {
  const query = new URLSearchParams({ days: String(scope.days) });
  if (scope.label !== "") query.set("label", scope.label);
  if (scope.environment !== "") query.set("environment", scope.environment);
  return query;
}

const base = "/api/v1/analytics/step-health";
const key = (scope: StepHealthScope) => [scope.label, scope.environment, scope.days];

/** GET /api/v1/analytics/step-health/types: one row per step type. Keeps the old rows while a new filter loads. */
export function useStepTypes(scope: StepHealthScope) {
  return useApiGet<StepTypes>(["analytics", "step-health", "types", ...key(scope)], `${base}/types?${scopeParams(scope).toString()}`, {
    placeholderData: keepPreviousData,
  });
}

/** GET /api/v1/analytics/step-health/breakdown: one step type by service or by job. */
export function useStepBreakdown(scope: StepHealthScope, use: string, by: StepBreakdownBy) {
  const query = scopeParams(scope);
  query.set("use", use);
  query.set("by", by);
  return useApiGet<StepBreakdown>(["analytics", "step-health", "breakdown", ...key(scope), use, by], `${base}/breakdown?${query.toString()}`, {
    // A new filter keeps the rows on screen; a new step type or grouping must not show the old one's rows.
    placeholderData: (previous) => (previous?.use === use && previous.by === by ? previous : undefined),
  });
}

/** The most runs asked for; the server's own limit. */
const runLimit = 500;

/**
 * GET /api/v1/analytics/step-health/runs: every run of one step type on one service (group "" = a step not run
 * per service) or one job.
 */
export function useStepRuns(scope: StepHealthScope, use: string, by: StepBreakdownBy, group: string) {
  const query = scopeParams(scope);
  query.set("use", use);
  query.set(by, group);
  query.set("limit", String(runLimit));
  return useApiGet<StepRuns>(["analytics", "step-health", "runs", ...key(scope), use, by, group], `${base}/runs?${query.toString()}`, {
    placeholderData: (previous, previousQuery) => {
      const [useBefore, byBefore, groupBefore] = previousQuery?.queryKey.slice(6) ?? [];
      return useBefore === use && byBefore === by && groupBefore === group ? previous : undefined;
    },
  });
}
