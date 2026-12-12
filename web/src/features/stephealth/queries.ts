import { keepPreviousData } from "@tanstack/react-query";
import { useApiGet } from "../../api/hooks";
import type { StepFailingRuns, StepHealth } from "../../api/types";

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

/** GET /api/v1/analytics/step-health. Keeps the old rows while a new filter loads. */
export function useStepHealth(scope: StepHealthScope) {
  return useApiGet<StepHealth>(
    ["analytics", "step-health", scope.label, scope.environment, scope.days],
    `/api/v1/analytics/step-health?${scopeParams(scope).toString()}`,
    { placeholderData: keepPreviousData },
  );
}

/** GET /api/v1/analytics/step-health/failures for one row (use and service; service "" = a step not run per service). */
export function useStepFailingRuns(
  scope: StepHealthScope,
  use: string,
  service: string,
) {
  const query = scopeParams(scope);
  query.set("use", use);
  query.set("service", service);
  return useApiGet<StepFailingRuns>(
    [
      "analytics",
      "step-health",
      "failures",
      scope.label,
      scope.environment,
      scope.days,
      use,
      service,
    ],
    `/api/v1/analytics/step-health/failures?${query.toString()}`,
  );
}
