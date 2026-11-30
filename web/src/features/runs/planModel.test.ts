import { describe, expect, it } from "vitest";
import { plansFixture, runIds } from "../../test/fixtures";
import type { PlanService, RunStep } from "../../api/types";
import { failedChecks, fallbackItems, taskNotes } from "./planModel";

describe("failedChecks", () => {
  it("returns only the checks that failed", () => {
    const plan = plansFixture[runIds.plannedFailedCheck]!;
    expect(failedChecks(plan)).toEqual([
      expect.objectContaining({
        name: "image-exists",
        service: "billing",
        status: "failed",
      }),
    ]);
  });

  it("is empty when every check passed or could not be verified, and before the plan has loaded", () => {
    expect(failedChecks(plansFixture[runIds.planned])).toEqual([]);
    expect(failedChecks(undefined)).toEqual([]);
  });
});

describe("fallbackItems", () => {
  it("finds the config files that came from the dev branch", () => {
    const found = fallbackItems(plansFixture[runIds.planned]);
    expect(
      found.map(({ service, item }) => `${service.name}/${item.name}`),
    ).toEqual(["backend-api/backend-api.env"]);
    expect(fallbackItems(plansFixture[runIds.plannedFailedCheck])).toEqual([]);
  });
});

describe("taskNotes", () => {
  const service: PlanService = {
    name: "web",
    group: "ops",
    version: "",
    image_digest: "",
    ecs_service: "",
    ecr_repository: "",
    previous_task_definition: "",
    previous_version: "",
    config: [],
    desired_count: 3,
    running_count: 2,
    scaling: { exists: true, min: 2, max: 10, suspended: false },
  };
  const step = (use: string, group = "ops"): RunStep => ({
    id: 1,
    name: use,
    use,
    group,
    position: 0,
    max_parallel: 0,
  });

  it("says nothing for a service no shutdown or resume step covers", () => {
    expect(
      taskNotes({ ...service, desired_count: undefined }, [
        step("ecs-restart"),
      ]),
    ).toEqual([]);
  });

  it("says how many tasks run, what auto scaling holds, and that a shutdown will stop them", () => {
    expect(taskNotes(service, [step("ecs-shutdown")])).toEqual([
      "Tasks: 2 running, 3 wanted",
      "Auto scaling: between 2 and 10 tasks",
      "Will stop; the count and auto scaling are saved on the service",
    ]);
  });

  it("names the recorded count and the run that recorded it for a resume", () => {
    const stopped = {
      ...service,
      desired_count: 0,
      running_count: 0,
      saved_state: { count: 3, run_id: 1042 },
      scaling: { exists: false, min: 0, max: 0, suspended: false },
    };
    expect(taskNotes(stopped, [step("ecs-resume")])).toEqual([
      "Tasks: 0 running",
      "No auto scaling",
      "Will resume to 3 tasks (recorded by run #1042)",
    ]);
  });

  it("knows a resume after a shutdown of the same group reads the count the shutdown records, when the service runs", () => {
    expect(
      taskNotes(service, [step("ecs-shutdown"), step("ecs-resume")]),
    ).toContain("Will resume to the count the shutdown step records");
  });

  it("does not promise a count when the service is already stopped and nothing is recorded", () => {
    const stopped = { ...service, desired_count: 0, running_count: 0 };
    const notes = taskNotes(stopped, [
      step("ecs-shutdown"),
      step("ecs-resume"),
    ]);
    expect(notes).toContain("Already stopped; nothing to record");
    expect(notes).not.toContain(
      "Will resume to the count the shutdown step records",
    );
  });

  it("says plainly that a recorded count wins over a service that already runs", () => {
    const running = {
      ...service,
      desired_count: 5,
      running_count: 5,
      saved_state: { count: 3, run_id: 1042 },
    };
    expect(taskNotes(running, [step("ecs-resume")])).toContain(
      "Running now with 5 tasks; will be set to 3 tasks recorded by run #1042",
    );
  });

  it("warns that active auto scaling is left alone by a shutdown of a stopped service with nothing recorded", () => {
    const stopped = { ...service, desired_count: 0, running_count: 0 };
    expect(taskNotes(stopped, [step("ecs-shutdown")])).toContain(
      "Auto scaling is still active and may start tasks again; the shutdown does not change it because nothing recorded its settings",
    );
    const lowered = {
      ...stopped,
      scaling: { exists: true, min: 0, max: 10, suspended: true },
    };
    expect(taskNotes(lowered, [step("ecs-shutdown")]).join("\n")).not.toContain(
      "still active",
    );
  });

  it("warns when a resume finds auto scaling paused and nothing recorded its settings", () => {
    const paused = {
      ...service,
      desired_count: 0,
      running_count: 0,
      saved_state: { count: 3, run_id: 1042 },
      scaling: { exists: true, min: 0, max: 10, suspended: true },
    };
    const warning =
      "Auto scaling is paused and nothing recorded its settings; set it by hand";
    expect(taskNotes(paused, [step("ecs-resume")])).toContain(warning);
    expect(
      taskNotes(
        {
          ...paused,
          saved_state: { ...paused.saved_state, scaling: paused.scaling },
        },
        [step("ecs-resume")],
      ),
    ).not.toContain(warning);
  });

  it("ignores steps of other groups", () => {
    expect(taskNotes(service, [step("ecs-shutdown", "other")])).toEqual([
      "Tasks: 2 running, 3 wanted",
      "Auto scaling: between 2 and 10 tasks",
    ]);
  });
});
