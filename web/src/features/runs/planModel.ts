// Small questions about a plan that more than one screen asks.
import type {
  Check,
  ConfigItem,
  Plan,
  PlanService,
  RunStep,
} from "../../api/types";

/** The checks that failed; the run cannot be started while there is one. A plan not loaded yet has none. */
export function failedChecks(plan: Plan | undefined): Check[] {
  return plan?.checks.filter((check) => check.status === "failed") ?? [];
}

/** Config items that used the dev branch because the version's own branch does not exist. */
export function fallbackItems(
  plan: Plan | undefined,
): { service: PlanService; item: ConfigItem }[] {
  return (plan?.services ?? []).flatMap((service) =>
    service.config
      .filter((item) => item.fallback)
      .map((item) => ({ service, item })),
  );
}

function tasks(count: number) {
  return `${count} ${count === 1 ? "task" : "tasks"}`;
}

/**
 * Plain sentences about the tasks of a service an ecs-shutdown or ecs-resume step covers: how many run now,
 * what auto scaling holds, and what the run will do. Empty for a service nothing of the kind covers.
 */
export function taskNotes(service: PlanService, steps: RunStep[]): string[] {
  if (service.desired_count === undefined) return [];
  const covering = steps.filter((step) => step.group === service.group);
  const shutdown = covering.some((step) => step.use === "ecs-shutdown");
  const resume = covering.some((step) => step.use === "ecs-resume");
  const desired = service.desired_count;
  const running = service.running_count ?? 0;
  const notes = [
    desired === running
      ? `Tasks: ${running} running`
      : `Tasks: ${running} running, ${desired} wanted`,
  ];
  if (service.scaling) {
    notes.push(
      service.scaling.exists
        ? `Auto scaling: between ${service.scaling.min} and ${service.scaling.max} tasks${service.scaling.suspended ? ", paused" : ""}`
        : "No auto scaling",
    );
  }
  if (shutdown) {
    notes.push(
      desired === 0 && !service.saved_state
        ? "Already stopped; nothing to record"
        : `Will stop; the count and auto scaling are saved on the service`,
    );
  }
  const live = service.scaling;
  if (shutdown && desired === 0 && !service.saved_state && live?.exists) {
    if (live.min > 0 || !live.suspended)
      notes.push(
        "Auto scaling is still active and may start tasks again; the shutdown does not change it because nothing recorded its settings",
      );
  }
  if (resume) {
    const saved = service.saved_state;
    if (shutdown && desired > 0)
      notes.push("Will resume to the count the shutdown step records");
    else if (saved && desired > 0)
      notes.push(
        `Running now with ${tasks(desired)}; will be set to ${tasks(saved.count)} recorded by run #${saved.run_id}`,
      );
    else if (saved)
      notes.push(
        `Will resume to ${tasks(saved.count)} (recorded by run #${saved.run_id})`,
      );
    else if (desired > 0)
      notes.push(`Keeps its ${tasks(desired)}; nothing is recorded to resume`);
    else notes.push("Will resume to the count named in the step");
    if (
      live?.exists &&
      live.min === 0 &&
      live.suspended &&
      !saved?.scaling?.exists
    )
      notes.push(
        "Auto scaling is paused and nothing recorded its settings; set it by hand",
      );
  }
  return notes;
}
