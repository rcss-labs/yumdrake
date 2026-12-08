import { act, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Plan, RunDetail } from "../../api/types";
import { runIds } from "../../test/fixtures";
import { delayNext, failNext, mockState, requests } from "../../test/server";
import { renderApp } from "../../test/render";
import { PlanPanel } from "./PlanPanel";

function runOf(id: number): RunDetail {
  return mockState().runs.find((run) => run.id === id)!;
}

async function renderPlan(id: number) {
  const view = renderApp(<PlanPanel run={runOf(id)} />);
  await screen.findByRole("table", { name: /plan/i });
  return view;
}

function rowOf(service: string) {
  return screen.getByRole("row", { name: new RegExp(`^${service}\\b`) });
}

describe("PlanPanel", () => {
  it("shows the version change, mutes the old one, and says unchanged when equal", async () => {
    const run = runOf(runIds.planned);
    const plan = mockState().plans[run.id]!;
    plan.services[1]!.previous_version = plan.services[1]!.version;
    await renderPlan(run.id);
    const changed = rowOf("backend-api");
    expect(within(changed).getByText("1.9.3")).toHaveClass("plan-old");
    expect(within(changed).getByText("1.9.4")).toBeInTheDocument();
    const versionCell = within(rowOf("billing")).getAllByRole("cell")[1]!;
    expect(within(versionCell).getByText("unchanged")).toHaveClass("plan-old");
    expect(
      within(rowOf("billing")).queryByText("1.9.3"),
    ).not.toBeInTheDocument();
    expect(
      within(changed).getByText(plan.services[0]!.previous_task_definition),
    ).toBeInTheDocument();
  });

  it('says "no version change" for a service the run does not deploy a version to, instead of an empty From and To', async () => {
    const plan = mockState().plans[runIds.planned]!;
    const service = plan.services[1]!;
    service.version = "";
    service.previous_version = "1.9.3";
    service.image_digest = "";
    service.config = [];
    await renderPlan(runIds.planned);
    const row = rowOf(service.name);
    expect(within(row).getByText("no version change")).toBeInTheDocument();
    expect(within(row).queryByText("unknown")).not.toBeInTheDocument();
    expect(within(row).queryByText("1.9.3")).not.toBeInTheDocument();
  });

  it("shows the tasks and what a shutdown or resume will do, only when the plan has them", async () => {
    const run = runOf(runIds.planned);
    const plan = mockState().plans[run.id]!;
    const service = plan.services[1]!;
    service.version = "";
    service.config = [];
    service.desired_count = 0;
    service.running_count = 0;
    service.scaling = { exists: false, min: 0, max: 0, suspended: false };
    service.saved_state = { count: 3, run_id: 1042 };
    run.steps = [
      {
        id: 99,
        name: "start",
        use: "ecs-resume",
        group: service.group,
        position: 9,
        max_parallel: 0,
        retry_attempts: 0,
      },
    ];
    await renderPlan(run.id);
    const row = rowOf(service.name);
    expect(
      within(row).getByText("Will resume to 3 tasks (recorded by run #1042)"),
    ).toBeInTheDocument();
    expect(
      within(rowOf(plan.services[0]!.name)).queryByText(/Tasks:/),
    ).not.toBeInTheDocument();
  });

  it("has no Tasks column when no service has task information", async () => {
    await renderPlan(runIds.planned);
    expect(
      screen.queryByRole("columnheader", { name: "Tasks" }),
    ).not.toBeInTheDocument();
  });

  it("lists added, removed and changed key names of a changed env file", async () => {
    await renderPlan(runIds.planned);
    const row = rowOf("backend-api");
    expect(within(row).getByText("changed")).toBeInTheDocument();
    expect(within(row).getByText("Added")).toBeInTheDocument();
    expect(within(row).getByText("FEATURE_X_ENABLED")).toBeInTheDocument();
    expect(within(row).getByText("Removed")).toBeInTheDocument();
    expect(within(row).getByText("OLD_TIMEOUT")).toBeInTheDocument();
    expect(within(row).getByText("DB_POOL_SIZE")).toBeInTheDocument();
  });

  it("counts names that look like values instead of showing them", async () => {
    const plan = mockState().plans[runIds.planned]!;
    plan.services[0]!.config[0]!.keys = {
      added: ["FEATURE_X_ENABLED"],
      removed: [],
      changed: [],
      hidden: 2,
    };
    await renderPlan(runIds.planned);
    const row = rowOf("backend-api");
    expect(within(row).getByText("FEATURE_X_ENABLED")).toBeInTheDocument();
    expect(
      within(row).getByText("2 names not shown because they look like values"),
    ).toBeInTheDocument();
  });

  it("says nothing about hidden names when there are none", async () => {
    await renderPlan(runIds.planned);
    expect(
      screen.queryByText(/not shown because they look like values/),
    ).not.toBeInTheDocument();
  });

  it("says only changed or unchanged for a TOML file, never keys", async () => {
    const plan = mockState().plans[runIds.planned]!;
    const toml = plan.services[1]!.config[0]!;
    toml.change = "changed";
    toml.keys = { added: ["LEAK_KEY"], removed: [], changed: [] };
    await renderPlan(runIds.planned);
    const row = rowOf("billing");
    expect(within(row).getByText("changed")).toBeInTheDocument();
    expect(within(row).queryByText("LEAK_KEY")).not.toBeInTheDocument();
    expect(within(row).queryByText("Added")).not.toBeInTheDocument();
  });

  it("shows a config file whose change could not be told as Unknown and does not count it as a change", async () => {
    const plan = mockState().plans[runIds.planned]!;
    for (const service of plan.services)
      for (const item of service.config) item.change = "unchanged";
    plan.services[1]!.config[0]!.change = "unknown";
    await renderPlan(runIds.planned);
    const row = rowOf("billing");
    expect(within(row).getByText("Unknown")).toBeInTheDocument();
    expect(screen.getByText(/no config files change/)).toBeInTheDocument();
  });

  it('shows a failed check as an error note with the service, detail and "This run cannot start"', async () => {
    // Task 4's RunActions hides Start for a failed check; this test covers the note only.
    await renderPlan(runIds.plannedFailedCheck);
    const note = screen.getByRole("alert");
    expect(note).toHaveTextContent("This run cannot start");
    expect(note).toHaveTextContent("image-exists");
    expect(note).toHaveTextContent("billing");
    expect(note).toHaveTextContent("Image billing:2.5.0 was not found in ECR");
  });

  it("shows no error note when no check failed", async () => {
    await renderPlan(runIds.planned);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByText(/This run cannot start/)).not.toBeInTheDocument();
  });

  it("names the services and the branch when env files came from the fallback branch", async () => {
    await renderPlan(runIds.planned);
    expect(
      screen.getByText(
        "Env files for backend-api come from branch dev because branch v1.9.4 does not exist",
      ),
    ).toBeInTheDocument();
  });

  it("writes one fallback sentence per branch and version, never mixing them", async () => {
    const plan = mockState().plans[runIds.planned]!;
    const billing = plan.services[1]!;
    billing.version = "2.4.0";
    billing.config[0]!.fallback = true;
    billing.config[0]!.branch = "main";
    await renderPlan(runIds.planned);
    expect(
      screen.getByText(
        "Env files for backend-api come from branch dev because branch v1.9.4 does not exist",
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "Env files for billing come from branch main because branch v2.4.0 does not exist",
      ),
    ).toBeInTheDocument();
  });

  it("does not invent a branch name when the plan has none", async () => {
    const plan = mockState().plans[runIds.planned]!;
    delete plan.services[0]!.config[0]!.branch;
    await renderPlan(runIds.planned);
    expect(
      screen.getByText(
        /Env files for backend-api come from another branch because branch v1\.9\.4/,
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText(/branch dev/)).not.toBeInTheDocument();
  });

  it("shows a line for checks that could not be verified", async () => {
    await renderPlan(runIds.planned);
    expect(screen.getByText(/could not be verified/i)).toHaveTextContent(
      "config-source-version",
    );
    expect(screen.getByText(/could not be verified/i)).toHaveTextContent(
      "billing",
    );
  });

  it("is open while planned and collapses to a one-line summary afterwards", async () => {
    const { container, unmount } = await renderPlan(runIds.planned);
    expect(container.querySelector("details")).toHaveAttribute("open");
    expect(
      screen.getByText("Plan: 2 services, 1 config file changes"),
    ).toBeInTheDocument();
    unmount();
    const done = renderApp(<PlanPanel run={runOf(runIds.succeeded)} />);
    await screen.findByText(/^Plan: 1 service/);
    expect(done.container.querySelector("details")).not.toHaveAttribute("open");
  });

  it("is open while waiting for approval", async () => {
    const { container } = await renderPlan(runIds.waitingApproval);
    expect(container.querySelector("details")).toHaveAttribute("open");
  });

  it('labels a restore "now" and "restored to", and warns about items not restored', async () => {
    const plan = mockState().plans[runIds.restoreSucceeded]!;
    const reason = plan.services
      .flatMap((s) => s.config)
      .find((item) => item.not_restored)!.not_restored!;
    await renderPlan(runIds.restoreSucceeded);
    expect(
      screen.getByRole("columnheader", { name: "Now" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("columnheader", { name: "Restored to" }),
    ).toBeInTheDocument();
    expect(screen.getByText(reason)).toBeInTheDocument();
    expect(screen.getAllByRole("row")[1]).toHaveTextContent(
      plan.services[0]!.target_task_definition!,
    );
  });

  it("lists the steps that run only after a failure in their own section, \"If the run fails\"", async () => {
    const plan = mockState().plans[runIds.planned]!;
    plan.services[0]!.steps = [
      { name: "restart", use: "ecs-restart" },
      { name: "tell-oncall", use: "slack-message", on_failure: true },
    ];
    await renderPlan(runIds.planned);
    const row = rowOf(plan.services[0]!.name);
    const ordinary = within(row).getByRole("region", { name: "Steps" });
    expect(within(ordinary).getByText("restart")).toBeInTheDocument();
    expect(within(ordinary).queryByText("tell-oncall")).not.toBeInTheDocument();
    const afterwards = within(row).getByRole("region", { name: "If the run fails" });
    expect(within(afterwards).getByText("tell-oncall")).toBeInTheDocument();
  });

  it("lists the steps of the on_success and always blocks in sections of their own", async () => {
    const plan = mockState().plans[runIds.planned]!;
    plan.services[0]!.steps = [
      { name: "restart", use: "ecs-restart" },
      { name: "tell-oncall", use: "slack-message", on_failure: true, phase: "on_failure" },
      { name: "tell-team", use: "slack-message", phase: "on_success" },
      { name: "cron-on", use: "events-rule", phase: "always" },
    ];
    await renderPlan(runIds.planned);
    const row = rowOf(plan.services[0]!.name);
    const succeeds = within(row).getByRole("region", { name: "When the run succeeds" });
    expect(within(succeeds).getByText("tell-team")).toBeInTheDocument();
    expect(within(succeeds).queryByText("cron-on")).not.toBeInTheDocument();
    const always = within(row).getByRole("region", { name: "In every case" });
    expect(within(always).getByText("cron-on")).toBeInTheDocument();
    const ordinary = within(row).getByRole("region", { name: "Steps" });
    expect(within(ordinary).queryByText("tell-team")).not.toBeInTheDocument();
    expect(within(row).getByRole("region", { name: "If the run fails" })).toBeInTheDocument();
  });

  it("shows a restored site in plain words: what goes back, what is removed, what is left alone and why", async () => {
    const plan = mockState().plans[runIds.restoreSucceeded]!;
    plan.services = [
      {
        ...plan.services[0]!,
        name: "marketing",
        ecs_service: "",
        previous_task_definition: "",
        previous_version: "",
        target_task_definition: "",
        version: "",
        config: [],
        steps: [
          {
            name: "restore-publish-publish",
            use: "restore-publish",
            to: "s3://site-bucket/live/",
            to_account: "666677778888",
            restore: {
              source_run: 7,
              source_step: "publish",
              bucket: "site-bucket",
              prefix: "live/",
              put_back: 3,
              remove: 1,
              left_alone: 1,
              left: [{ key: "a.html", reason: "changed since run #7" }],
            },
          },
        ],
      },
    ];
    await renderPlan(runIds.restoreSucceeded);
    const row = rowOf("marketing");
    expect(
      within(row).getByText(
        /Put the site at s3:\/\/site-bucket\/live\/ back as run #7 found it \(written with account 666677778888\)/,
      ),
    ).toBeInTheDocument();
    expect(
      within(row).getByText("3 files put back, 1 removed, 1 left alone"),
    ).toBeInTheDocument();
    expect(
      within(row).getByText("Left alone: a.html: changed since run #7"),
    ).toBeInTheDocument();
    // A site has no version to restore to.
    expect(within(row).getAllByRole("cell")[2]).toHaveTextContent("–");
  });

  it("shows a weight shift as a table: each set identifier now and after, the others unchanged", async () => {
    const plan = mockState().plans[runIds.planned]!;
    plan.services[0]!.steps = [
      {
        name: "shift",
        use: "route53-record",
        route53: {
          zone: "Z1",
          zone_name: "example.com",
          private: false,
          account: "999999999999",
          name: "app.example.com",
          type: "A",
          mode: "weights",
          changes: [
            { before: { set_identifier: "blue", weight: 100 }, after: { set_identifier: "blue", weight: 0 } },
            { before: { set_identifier: "green", weight: 0 }, after: { set_identifier: "green", weight: 100 } },
          ],
          set_identifiers: ["blue", "green", "red"],
          others: [{ set_identifier: "red", weight: 50 }],
        },
      },
    ];
    await renderPlan(runIds.planned);
    const table = screen.getByRole("table", { name: "Weights" });
    const cellsOf = (identifier: string) =>
      within(within(table).getByRole("row", { name: new RegExp(`^${identifier}\\b`) }))
        .getAllByRole("cell")
        .map((cell) => cell.textContent);
    expect(cellsOf("blue")).toEqual(["blue", "100", "0"]);
    expect(cellsOf("green")).toEqual(["green", "0", "100"]);
    expect(cellsOf("red")).toEqual(["red", "50", "unchanged"]);
    expect(within(table).getByRole("columnheader", { name: "After" })).toBeInTheDocument();
  });

  it('labels a deploy "From" and "To"', async () => {
    await renderPlan(runIds.planned);
    expect(
      screen.getByRole("columnheader", { name: "From" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("columnheader", { name: "To" }),
    ).toBeInTheDocument();
  });

  it("shows plain text, not an error page, while the run has no plan yet", async () => {
    const run = { ...runOf(runIds.planned), id: 9999 };
    renderApp(<PlanPanel run={run} />);
    await waitFor(() =>
      expect(
        screen.getByText(/loading plan|not planned yet/i),
      ).toBeInTheDocument(),
    );
    expect(screen.queryByText("Something went wrong")).not.toBeInTheDocument();
  });

  it("never renders a value, even one a plan carries in a field the component does not read", async () => {
    const secret = "hunter2-s3cret-value";
    const plan = mockState().plans[runIds.planned]!;
    const item = plan.services[0]!
      .config[0]! as Plan["services"][number]["config"][number] &
      Record<string, unknown>;
    item.value = secret;
    item.content = secret;
    (item.keys as unknown as Record<string, unknown>).values = {
      DB_POOL_SIZE: secret,
    };
    (plan.services[0]! as unknown as Record<string, unknown>).env_values = {
      DB_POOL_SIZE: secret,
    };
    await renderPlan(runIds.planned);
    expect(document.body.textContent).not.toContain(secret);
  });
});

describe("PlanPanel after the run has failed its preflight", () => {
  it("shows the failed check note without opening the plan card", async () => {
    const run = runOf(runIds.plannedFailedCheck);
    run.state = "failed";
    renderApp(<PlanPanel run={run} />);
    expect(await screen.findByText("This run cannot start.")).toBeVisible();
  });

  it("shows the plan when the run left resolving while the first plan request was still in flight", async () => {
    const run = { ...runOf(runIds.planned), state: "resolving" as const };
    // The first request was answered "not planned yet" a moment before the plan existed; it is slow to arrive.
    delayNext("GET", `/api/v1/runs/${run.id}/plan`, 200);
    failNext(
      "GET",
      `/api/v1/runs/${run.id}/plan`,
      404,
      "not_found",
      "plan not found",
    );
    const { rerender } = renderApp(<PlanPanel run={run} />);
    await waitFor(() =>
      expect(requests.some((request) => request.path.endsWith("/plan"))).toBe(
        true,
      ),
    );
    // The state event arrives while that request is pending.
    act(() => rerender(<PlanPanel run={{ ...run, state: "planned" }} />));
    expect(
      await screen.findByRole("table", { name: /plan/i }),
    ).toBeInTheDocument();
  });

  it("shows the steps of a service without ECS fields in plain words, with dashes instead of versions", async () => {
    const plan = mockState().plans[runIds.planned]!;
    const service = plan.services[1]!;
    Object.assign(service, {
      version: "",
      previous_version: "",
      image_digest: "",
      ecs_service: "",
      ecr_repository: "",
      previous_task_definition: "",
      config: [],
      steps: [
        { name: "fetch", use: "s3-action", do: "get", from: "s3://builds/1.2.3/", from_account: "555566667777", to: "in", source: { prefix: true, count: 42, total_size: 19_188_736 } },
        { name: "wipe", use: "s3-action", do: "delete", target: "s3://site-bucket/old/", account: "111122223333", max_objects: 10, matched: { count: 4, total_size: 40 } },
        { name: "build", use: "run-code", image: "node:22", path: "web", code_sha256: "0123456789abcdef" },
        { name: "publish", use: "s3-publish", from: "dist", to: "s3://site-bucket/live/", to_account: "666677778888", delete: false },
        { name: "flush", use: "cf-invalidation", distribution: "E1", paths: ["/*"] },
        { name: "probe", use: "verify", url: "https://example.org", expect_status: 200 },
        { name: "broken", use: "s3-action", do: "get", from: "s3://nope/", unreadable: true },
      ],
    });
    await renderPlan(runIds.planned);
    const row = rowOf(service.name);
    const steps = within(within(row).getByRole("region", { name: "Steps" }));
    expect(steps.getByText(/Copy s3:\/\/builds\/1.2.3\/ \(read with account 555566667777\) into the workspace as "in"/)).toBeInTheDocument();
    expect(steps.getByText("42 objects, 18.3 MB under s3://builds/1.2.3/")).toBeInTheDocument();
    expect(steps.getByText("4 objects, 40 B (at most 10)").tagName).toBe("STRONG");
    expect(steps.getByText(/Run node:22 in "web"/)).toBeInTheDocument();
    expect(steps.getByText("code sha256 0123456789ab")).toBeInTheDocument();
    expect(steps.getByText(/removes files not in the new tree: no/)).toBeInTheDocument();
    expect(steps.getByText("The files to change are known after the build, when the step runs.")).toBeInTheDocument();
    expect(steps.getByText("Invalidate /* on distribution E1")).toBeInTheDocument();
    expect(steps.getByText("Check that https://example.org answers 200")).toBeInTheDocument();
    expect(steps.getByText(/could not read what this step works on/)).toBeInTheDocument();
    expect(within(row).queryByText("unknown")).not.toBeInTheDocument();
    expect(within(within(row).getAllByRole("cell")[2]!).getByText("–")).toBeInTheDocument();
  });

  it("shows no Steps section for a service without steps", async () => {
    await renderPlan(runIds.planned);
    expect(screen.queryByRole("region", { name: "Steps" })).not.toBeInTheDocument();
  });
});
