import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { http, HttpResponse } from "msw";
import { Route, Routes } from "react-router-dom";
import {
  delayNext,
  failNext,
  jobManagerMe,
  mockState,
  requests,
  server,
  viewerMe,
} from "../../test/server";
import { renderApp } from "../../test/render";
import { JobPage } from "./JobPage";

function renderJob(route: string, me = jobManagerMe) {
  return renderApp(
    <Routes>
      <Route path="/jobs" element={<p>Jobs list</p>} />
      <Route path="/jobs/:id" element={<JobPage />} />
    </Routes>,
    { route, me },
  );
}

// Fixture job 1 has one group; make it a two-group job whose second step waits for the whole first step.
function makeTwoGroupJob() {
  const definition = mockState().jobs[0]!.definition!;
  definition.groups = [
    {
      id: "backends",
      label: "Backend services",
      services: ["backend-api", "worker"],
      needs_version: true,
      line: 6,
    },
    {
      id: "billing",
      label: "Billing",
      services: ["billing"],
      needs_version: true,
      line: 9,
    },
  ];
  definition.steps = [
    {
      name: "config-backends",
      use: "copy-config",
      group: "backends",
      max_parallel: 4,
      timeout: 0,
      needs: [],
      line: 14,
    },
    {
      name: "roll-backends",
      use: "deploy-ecs",
      group: "backends",
      max_parallel: 0,
      timeout: 1800 * 1e9,
      needs: [{ step: "config-backends", scope: "service", line: 19 }],
      line: 17,
    },
    {
      name: "config-billing",
      use: "copy-config",
      group: "billing",
      max_parallel: 0,
      timeout: 0,
      needs: [{ step: "config-backends", scope: "step", line: 25 }],
      line: 22,
    },
  ];
}

const definitionPanel = () =>
  screen.findByRole("tabpanel", { name: "Definition" });

// The Steps card opens as a diagram; its List view shows every fact of every step.
const listPanel = async () => {
  const panel = await definitionPanel();
  await userEvent.click(within(panel).getByRole("button", { name: "List" }));
  return panel;
};

describe("the job page", () => {
  it("opens the job of its own id and shows nothing of another job for an old numeric address", async () => {
    renderJob("/jobs/3");
    expect(
      await screen.findByRole("heading", { name: "Job not found" }),
    ).toBeInTheDocument();
    expect(screen.queryByText("Portal services")).not.toBeInTheDocument();
  });

  it("shows the header facts for a two-group job", async () => {
    makeTwoGroupJob();
    renderJob("/jobs/deploy-backend");
    expect(
      await screen.findByRole("heading", {
        level: 1,
        name: "Backend and microservices",
      }),
    ).toBeInTheDocument();
    const crumbs = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(within(crumbs).getByRole("link", { name: "Jobs" })).toHaveAttribute(
      "href",
      "/jobs",
    );
    expect(within(crumbs).getByText("Backend")).toBeInTheDocument();
    expect(screen.getByText("deploy-backend")).toBeInTheDocument();
    expect(screen.getByText("Deploys 3 services")).toBeInTheDocument();
    expect(screen.getByText("Needs approval in prod")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Run this job" })).toBeEnabled();
  });

  it("opens on the History tab when no tab is asked for", async () => {
    renderJob("/jobs/deploy-backend");
    expect(await screen.findByRole("tab", { name: "History" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(screen.getByRole("tab", { name: "Definition" })).toHaveAttribute(
      "aria-selected",
      "false",
    );
  });

  it("opens the Run tab from the Run this job button", async () => {
    const view = renderJob("/jobs/deploy-backend?tab=definition");
    await definitionPanel();
    await userEvent.click(screen.getByRole("button", { name: "Run this job" }));
    expect(view.location().search).toBe("?tab=run");
    expect(
      await screen.findByRole("tabpanel", { name: "Run" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Run" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
  });

  it("cannot run a job that was never read successfully", async () => {
    renderJob("/jobs/release-platform");
    expect(
      await screen.findByRole("button", { name: "Run this job" }),
    ).toBeDisabled();
  });

  it("says no approval is needed when the definition has none", async () => {
    renderJob("/jobs/deploy-billing");
    expect(await screen.findByText("No approval needed")).toBeInTheDocument();
  });

  it("shows not found for an unknown id, and for a row number, with a way back to Jobs", async () => {
    renderJob("/jobs/999");
    expect(
      await screen.findByRole("heading", { name: "Job not found" }),
    ).toBeInTheDocument();
    await userEvent.click(screen.getByRole("link", { name: "Go to Jobs" }));
    expect(await screen.findByText("Jobs list")).toBeInTheDocument();
  });

  it("shows a loading state, then a readable error with a retry", async () => {
    delayNext("GET", "/api/v1/jobs/deploy-backend", 50);
    failNext(
      "GET",
      "/api/v1/jobs/deploy-backend",
      500,
      "internal",
      "The database is down",
    );
    renderJob("/jobs/deploy-backend");
    expect(await screen.findByText("Loading")).toBeInTheDocument();
    expect(await screen.findByText("The database is down")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(
      await screen.findByRole("heading", {
        level: 1,
        name: "Backend and microservices",
      }),
    ).toBeInTheDocument();
  });

  it("lists groups, services and steps with the dependency wording for both scopes", async () => {
    makeTwoGroupJob();
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    expect(within(panel).getByText("Backend services")).toBeInTheDocument();
    expect(within(panel).getByText("backend-api")).toBeInTheDocument();
    expect(within(panel).getByText("worker")).toBeInTheDocument();
    expect(within(panel).getByText("Billing")).toBeInTheDocument();
    const roll = within(panel).getByRole("listitem", { name: "roll-backends" });
    expect(within(roll).getByText("deploy-ecs")).toBeInTheDocument();
    expect(
      within(roll).getByText("After config-backends, per service"),
    ).toBeInTheDocument();
    expect(within(roll).getByText("Timeout 30 minutes")).toBeInTheDocument();
    const billing = within(panel).getByRole("listitem", {
      name: "config-billing",
    });
    expect(
      within(billing).getByText("After config-backends, the whole step"),
    ).toBeInTheDocument();
    const first = within(panel).getByRole("listitem", {
      name: "config-backends",
    });
    expect(within(first).getByText("Up to 4 at a time")).toBeInTheDocument();
  });

  it("keeps the toolbar and the status notes above the Steps, which come before the other sections", async () => {
    makeTwoGroupJob();
    mockState().jobs.find((job) => job.id === 1)!.sync_error = "GitHub said no";
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await definitionPanel();
    const following = (a: Element, b: Element) =>
      Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
    const note = within(panel).getByText(/The last read from GitHub failed/);
    const reread = within(panel).getByRole("button", { name: "Re-read from GitHub" });
    const steps = within(panel).getByRole("heading", { name: "Steps" });
    expect(following(reread, steps)).toBe(true);
    expect(following(note, steps)).toBe(true);
    expect(following(steps, within(panel).getByRole("heading", { name: "Groups" }))).toBe(true);
    expect(following(steps, within(panel).getByRole("heading", { name: "Notifications" }))).toBe(true);
  });

  it("opens the Steps as a flow diagram, ahead of the other sections, with the job file last", async () => {
    makeTwoGroupJob();
    const definition = mockState().jobs.find((job) => job.id === 1)!.definition!;
    definition.on_success = {
      steps: [
        { name: "tell-team", use: "slack-message", group: "backends", max_parallel: 0, timeout: 0, needs: [], line: 40 },
      ],
    };
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await definitionPanel();
    expect(within(panel).getByRole("region", { name: "Backend services" })).toBeInTheDocument();
    expect(within(panel).getByRole("button", { name: /^roll-backends,/ })).toBeInTheDocument();
    expect(within(panel).queryByRole("listitem", { name: "roll-backends" })).not.toBeInTheDocument();
    expect(within(panel).queryByRole("complementary")).not.toBeInTheDocument();

    const following = (a: Element, b: Element) =>
      Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
    const steps = within(panel).getByRole("heading", { name: "Steps" });
    const jobFile = within(panel).getByRole("region", { name: "Job file" });
    for (const heading of within(panel).getAllByRole("heading", { level: 2 })) {
      expect(following(heading, jobFile)).toBe(true);
    }
    expect(following(steps, within(panel).getByRole("heading", { name: "Groups" }))).toBe(true);
    expect(within(panel).getByRole("heading", { name: "When the run succeeds" })).toBeInTheDocument();
    // The job file's block (with its Copy button) is the last thing in the tab.
    const block = jobFile.closest(".ui-code-wrap")!;
    expect(block.nextElementSibling).toBeNull();
    expect(block.parentElement!.lastElementChild).toBe(block);
  });

  it("shows which events the job notifies and the webhook's host, never its path or secret", async () => {
    const definition = mockState().jobs.find((job) => job.id === 1)!.definition!;
    definition.notify_on = ["failed", "needs_reconciliation"];
    definition.webhook = {
      url: "https://hooks.example.com/services/T0/B0/token-in-the-path",
      secret: "deploy_hook_key",
      line: 7,
    };
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await definitionPanel();
    expect(
      within(panel).getByText("Notifies on: failed, needs_reconciliation"),
    ).toBeInTheDocument();
    expect(
      within(panel).getByText("Webhook: hooks.example.com, signed with deploy_hook_key"),
    ).toBeInTheDocument();
    expect(panel).not.toHaveTextContent("token-in-the-path");
  });

  it("says every event is sent when the job has no notify.on", async () => {
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await definitionPanel();
    expect(within(panel).getByText("Notifies on: every event")).toBeInTheDocument();
    expect(within(panel).queryByText(/^Webhook:/)).not.toBeInTheDocument();
  });

  it("says a verify step with health checks the service's health address, and shows what it expects", async () => {
    makeTwoGroupJob();
    const steps = mockState().jobs.find((job) => job.id === 1)!.definition!
      .steps;
    steps.push({
      name: "probe",
      use: "verify",
      group: "backends",
      max_parallel: 0,
      timeout: 0,
      health: true,
      expect_status: 204,
      needs: [],
      line: 30,
    });
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const probe = within(panel).getByRole("listitem", { name: "probe" });
    expect(
      within(probe).getByText("Checks the health address of each service"),
    ).toBeInTheDocument();
    expect(within(probe).getByText("Expects status 204")).toBeInTheDocument();
  });

  it("lists the steps that run when the run succeeds and in every case, each in a section of its own", async () => {
    makeTwoGroupJob();
    const definition = mockState().jobs.find((job) => job.id === 1)!.definition!;
    const step = (name: string, use: string) => ({
      name, use, group: "backends", max_parallel: 0, timeout: 0, needs: [], line: 40,
    });
    definition.on_success = { steps: [step("tell-team", "slack-message")] };
    definition.always = { steps: [step("start-cron-again", "events-rule")] };
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const success = within(panel).getByRole("heading", { name: "When the run succeeds" }).closest("section, div")!;
    expect(within(success as HTMLElement).getByRole("listitem", { name: "tell-team" })).toBeInTheDocument();
    const always = within(panel).getByRole("heading", { name: "In every case" }).closest("section, div")!;
    expect(within(always as HTMLElement).getByRole("listitem", { name: "start-cron-again" })).toBeInTheDocument();
    expect(within(always as HTMLElement).queryByRole("listitem", { name: "tell-team" })).not.toBeInTheDocument();
  });

  it("shows how long a verify step needs a healthy service and the fallback count of a resume step", async () => {
    makeTwoGroupJob();
    const steps = mockState().jobs.find((job) => job.id === 1)!.definition!
      .steps;
    steps.push(
      {
        name: "check",
        use: "verify",
        group: "backends",
        max_parallel: 0,
        timeout: 300 * 1e9,
        stable_for: 45 * 1e9,
        needs: [],
        line: 30,
      },
      {
        name: "start",
        use: "ecs-resume",
        group: "backends",
        max_parallel: 0,
        timeout: 0,
        count: 3,
        needs: [],
        line: 33,
      },
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const check = within(panel).getByRole("listitem", { name: "check" });
    expect(
      within(check).getByText("Healthy for 45 seconds"),
    ).toBeInTheDocument();
    expect(within(check).getByText("Timeout 5 minutes")).toBeInTheDocument();
    expect(
      within(within(panel).getByRole("listitem", { name: "start" })).getByText(
        "Resumes to 3 tasks when nothing was recorded",
      ),
    ).toBeInTheDocument();
  });

  it("shows the when of a step", async () => {
    makeTwoGroupJob();
    const steps = mockState().jobs.find((job) => job.id === 1)!.definition!
      .steps;
    steps.push({
      name: "invalidate-cdn",
      use: "cf-invalidation",
      group: "backends",
      max_parallel: 0,
      timeout: 0,
      when: '{label} == "prod"',
      needs: [],
      line: 40,
    });
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const step = within(panel).getByRole("listitem", { name: "invalidate-cdn" });
    expect(
      within(step).getByText('When {label} == "prod"'),
    ).toBeInTheDocument();
    // A step without a when says nothing about it.
    const roll = within(panel).getByRole("listitem", { name: "roll-backends" });
    expect(within(roll).queryByText(/^When /)).not.toBeInTheDocument();
  });

  it("words the fields of an asg-action step, not the ECS sentence for its count", async () => {
    makeTwoGroupJob();
    mockState().jobs.find((job) => job.id === 1)!.definition!.steps.push({
      name: "scale",
      use: "asg-action",
      group: "backends",
      max_parallel: 0,
      timeout: 0,
      do: "set",
      min: "1",
      max: "{workers}",
      desired: "2",
      count: 3,
      needs: [],
      line: 40,
    });
    renderJob("/jobs/deploy-backend?tab=definition");
    const item = within(await listPanel()).getByRole("listitem", { name: "scale" });
    expect(within(item).getByText("Starts 3 instances when nothing was recorded")).toBeInTheDocument();
    expect(within(item).getByText("Does: set")).toBeInTheDocument();
    expect(within(item).getByText("Sets: min 1, max {workers}, desired 2")).toBeInTheDocument();
    expect(within(item).queryByText(/Resumes to/)).not.toBeInTheDocument();
  });

  it("shows the do of an rds-action snapshot step on the Definition tab", async () => {
    makeTwoGroupJob();
    mockState().jobs.find((job) => job.id === 1)!.definition!.steps.push({
      name: "snap",
      use: "rds-action",
      group: "backends",
      max_parallel: 0,
      timeout: 0,
      do: "snapshot",
      needs: [],
      line: 41,
    });
    renderJob("/jobs/deploy-backend?tab=definition");
    const item = within(await listPanel()).getByRole("listitem", { name: "snap" });
    expect(within(item).getByText("Does: snapshot")).toBeInTheDocument();
  });

  it("lists the fields of the lambda steps", async () => {
    makeTwoGroupJob();
    const base = { group: "backends", max_parallel: 0, timeout: 0, needs: [], line: 40 };
    mockState().jobs.find((job) => job.id === 1)!.definition!.steps.push(
      { ...base, name: "ship", use: "lambda-deploy", from: "src/dist", alias: "live" },
      { ...base, name: "warm", use: "lambda-invoke", payload: '{"mode":"warm"}', qualifier: "live", expect_text: "ok" },
      { ...base, name: "e2e", use: "github-workflow", repo: "example-org/e2e", workflow: "smoke.yml", ref: "main", inputs: { env: "{env}", version: "{version}" } },
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const ship = within(panel).getByRole("listitem", { name: "ship" });
    expect(within(ship).getByText("From: src/dist")).toBeInTheDocument();
    expect(within(ship).getByText("Alias: live")).toBeInTheDocument();
    const warm = within(panel).getByRole("listitem", { name: "warm" });
    expect(within(warm).getByText('Payload: {"mode":"warm"}')).toBeInTheDocument();
    expect(within(warm).getByText("Qualifier: live")).toBeInTheDocument();
    expect(within(warm).getByText("Expects text: ok")).toBeInTheDocument();
    const e2e = within(panel).getByRole("listitem", { name: "e2e" });
    expect(within(e2e).getByText("Repository: example-org/e2e")).toBeInTheDocument();
    expect(within(e2e).getByText("Workflow: smoke.yml")).toBeInTheDocument();
    expect(within(e2e).getByText("Ref: main")).toBeInTheDocument();
    expect(within(e2e).getByText("Input: env={env}")).toBeInTheDocument();
    expect(within(e2e).getByText("Input: version={version}")).toBeInTheDocument();
  });

  it("lists the fields of an http-request step, with the secret header named and no value", async () => {
    makeTwoGroupJob();
    mockState().jobs.find((job) => job.id === 1)!.definition!.steps.push({
      name: "status-page",
      use: "http-request",
      group: "backends",
      max_parallel: 0,
      timeout: 30_000_000_000,
      method: "POST",
      url: "https://status.example.com/api/maintenance",
      headers: { "X-Source": "yumdrake-{env}", "X-Alpha": "1" },
      secrets: { Authorization: "status_page_token" },
      body: '{"state":"started"}',
      expect_status: 201,
      expect_text: '"ok":true',
      needs: [],
      line: 40,
    });
    renderJob("/jobs/deploy-backend?tab=definition");
    const item = within(await listPanel()).getByRole("listitem", { name: "status-page" });
    expect(within(item).getByText("Method: POST")).toBeInTheDocument();
    expect(within(item).getByText("URL: https://status.example.com/api/maintenance")).toBeInTheDocument();
    expect(within(item).getByText("Header: X-Alpha: 1")).toBeInTheDocument();
    expect(within(item).getByText("Header: X-Source: yumdrake-{env}")).toBeInTheDocument();
    expect(within(item).getByText("Secret: Authorization ← status_page_token")).toBeInTheDocument();
    expect(within(item).getByText('Body: {"state":"started"}')).toBeInTheDocument();
    expect(within(item).getByText("Expects status 201")).toBeInTheDocument();
    expect(within(item).getByText('Expects text: "ok":true')).toBeInTheDocument();
  });

  it("words the fields of an ecs-run-task and an ecs-scale step", async () => {
    makeTwoGroupJob();
    const steps = mockState().jobs.find((job) => job.id === 1)!.definition!.steps;
    steps.push(
      {
        name: "migrate",
        use: "ecs-run-task",
        group: "backends",
        max_parallel: 0,
        timeout: 600_000_000_000,
        command: ["./manage", "migrate", "--env={env}"],
        container: "app",
        needs: [],
        line: 41,
      },
      {
        name: "size",
        use: "ecs-scale",
        group: "backends",
        max_parallel: 0,
        timeout: 0,
        min: "2",
        desired: "{workers}",
        needs: [],
        line: 45,
      },
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const migrate = within(panel).getByRole("listitem", { name: "migrate" });
    expect(within(migrate).getByText('Command: ["./manage","migrate","--env={env}"]')).toBeInTheDocument();
    expect(within(migrate).getByText("Container: app")).toBeInTheDocument();
    const size = within(panel).getByRole("listitem", { name: "size" });
    expect(within(size).getByText("Sets: min 2, desired {workers}")).toBeInTheDocument();
  });

  it("words the pattern, the watch and the limit of a log-check step, and not as sizes", async () => {
    const base = { group: "backends", max_parallel: 0, timeout: 0, needs: [], line: 40 };
    mockState().jobs[0]!.definition!.steps.push(
      { ...base, name: "watch-errors", use: "log-check", pattern: "?ERROR ?panic", max: "5", watch: 300e9 },
      { ...base, name: "watch-any", use: "log-check", pattern: "FATAL", watch: 60e9 },
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const errors = within(panel).getByRole("listitem", { name: "watch-errors" });
    expect(within(errors).getByText("Pattern: ?ERROR ?panic")).toBeInTheDocument();
    expect(within(errors).getByText("Watches the log for 5 minutes")).toBeInTheDocument();
    expect(within(errors).getByText("At most 5 matching lines allowed")).toBeInTheDocument();
    expect(within(errors).queryByText(/^Sets:/)).not.toBeInTheDocument();
    const any = within(panel).getByRole("listitem", { name: "watch-any" });
    expect(within(any).getByText("Watches the log for 1 minute")).toBeInTheDocument();
    expect(within(any).getByText("No matching line allowed")).toBeInTheDocument();
  });

  it("shows retry and the channel and text of a slack-message step", async () => {
    const base = { group: "backends", max_parallel: 0, timeout: 0, needs: [], line: 40 };
    mockState().jobs[0]!.definition!.steps.push(
      { ...base, name: "flaky", use: "verify", url: "https://example.org", retry: { attempts: 3, wait: 30e9 } },
      { ...base, name: "tell", use: "slack-message", channel: "#support", text: "{service} {version} is going to {env}" },
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const item = (name: string) => within(panel).getByRole("listitem", { name });
    expect(within(item("flaky")).getByText("Retry: up to 3 tries, waiting 30 seconds before each new one")).toBeInTheDocument();
    expect(within(item("tell")).getByText("Channel: #support")).toBeInTheDocument();
    expect(within(item("tell")).getByText("Message: {service} {version} is going to {env}")).toBeInTheDocument();
  });

  it("lists the outputs a run-code step declares", async () => {
    const base = { group: "backends", max_parallel: 0, timeout: 0, needs: [], line: 40 };
    mockState().jobs[0]!.definition!.steps.push(
      { ...base, name: "build", use: "run-code", image: "node:22-slim", code: "true", outputs: ["bundle", "number"] },
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    expect(within(within(panel).getByRole("listitem", { name: "build" })).getByText("Outputs: bundle, number")).toBeInTheDocument();
  });

  it("lists the fields of the generic steps, and the length of code instead of the code", async () => {
    const base = {
      group: "backends",
      max_parallel: 0,
      timeout: 0,
      needs: [],
      line: 40,
    };
    mockState().jobs[0]!.definition!.steps.push(
      {
        ...base,
        name: "delete-old",
        use: "s3-action",
        do: "delete",
        target: "s3://site-bucket/old/",
        account: "111122223333",
        max_objects: 10,
      },
      {
        ...base,
        name: "promote",
        use: "ecr-promote",
        from: "apps/api",
        from_account: "555566667777",
        from_region: "eu-central-1",
        tag: "stable",
      },
      {
        ...base,
        name: "checkout",
        use: "git-checkout",
        repo: "example-org/example-app",
        ref: "{version}",
        to: "app",
      },
      {
        ...base,
        name: "build",
        use: "run-code",
        image: "node:22",
        path: "web",
        keep: ["dist"],
        code: "npm ci\nnpm run build\n",
        env: { MODE: "prod" },
        secrets: { NPM_TOKEN: "npm_token" },
        cpu: 1024,
        memory: 2048,
        cache: "npm",
      },
      {
        ...base,
        name: "publish",
        use: "s3-publish",
        from: "dist",
        to: "s3://site-bucket/live/",
        to_account: "666677778888",
        delete: true,
        last: ["*.html"],
        cache_control: [{ match: "*.js", value: "max-age=31536000" }],
      },
      {
        ...base,
        name: "flush",
        use: "cf-invalidation",
        distribution: "E123",
        paths: ["/*"],
      },
      {
        ...base,
        name: "probe",
        use: "verify",
        url: "https://example.org",
        expect_status: 200,
        expect_text: "ok",
      },
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const item = (name: string) =>
      within(panel).getByRole("listitem", { name });
    expect(
      within(item("delete-old")).getByText("Does: delete"),
    ).toBeInTheDocument();
    expect(
      within(item("delete-old")).getByText("Target: s3://site-bucket/old/"),
    ).toBeInTheDocument();
    expect(
      within(item("delete-old")).getByText("Account: 111122223333"),
    ).toBeInTheDocument();
    expect(
      within(item("delete-old")).getByText("At most 10 objects"),
    ).toBeInTheDocument();
    expect(within(item("promote")).getByText("From: apps/api (account 555566667777)")).toBeInTheDocument();
    expect(within(item("promote")).getByText("From region: eu-central-1")).toBeInTheDocument();
    expect(within(item("promote")).getByText("Extra tag: stable")).toBeInTheDocument();
    expect(
      within(item("checkout")).getByText("Repository: example-org/example-app"),
    ).toBeInTheDocument();
    expect(within(item("checkout")).getByText("Ref: {version}")).toBeInTheDocument();
    expect(within(item("checkout")).getByText("To: app")).toBeInTheDocument();
    expect(
      within(item("build")).getByText("code: 3 lines"),
    ).toBeInTheDocument();
    expect(within(item("build")).queryByText(/npm ci/)).not.toBeInTheDocument();
    expect(
      within(item("build")).getByText("Env: MODE=prod"),
    ).toBeInTheDocument();
    expect(
      within(item("build")).getByText("Secret: NPM_TOKEN ← npm_token"),
    ).toBeInTheDocument();
    expect(within(item("build")).getByText("Keeps: dist")).toBeInTheDocument();
    expect(
      within(item("publish")).getByText(
        "To: s3://site-bucket/live/ (account 666677778888)",
      ),
    ).toBeInTheDocument();
    expect(
      within(item("publish")).getByText(
        "Removes files not in the new tree: yes",
      ),
    ).toBeInTheDocument();
    expect(
      within(item("publish")).getByText(
        "Cache-Control for *.js: max-age=31536000",
      ),
    ).toBeInTheDocument();
    expect(
      within(item("flush")).getByText("Invalidates: /*"),
    ).toBeInTheDocument();
    expect(
      within(item("probe")).getByText("Expects status 200"),
    ).toBeInTheDocument();
    expect(
      within(item("probe")).getByText("URL: https://example.org"),
    ).toBeInTheDocument();
  });

  it("says which include a step came from, and nothing for a step written in the job file", async () => {
    mockState().jobs[0]!.definition!.steps.push({
      name: "backend-verify",
      use: "verify",
      group: "backends",
      max_parallel: 0,
      timeout: 0,
      needs: [],
      line: 40,
      include: {
        file: "shared/deploy-and-verify.yaml",
        as: "backend",
        step: "verify",
      },
    });
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await listPanel();
    const item = within(panel).getByRole("listitem", { name: "backend-verify" });
    expect(
      within(item).getByText(
        "From include shared/deploy-and-verify.yaml, as backend (its step verify)",
      ),
    ).toBeInTheDocument();
    expect(within(panel).queryAllByText(/From include/)).toHaveLength(1);
  });

  it("shows where the job is read from and when", async () => {
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await definitionPanel();
    expect(
      within(panel).getByText("example-org/deploy-jobs"),
    ).toBeInTheDocument();
    expect(within(panel).getByText("main")).toBeInTheDocument();
    expect(
      within(panel).getByText("jobs/deploy-backend.yaml"),
    ).toBeInTheDocument();
    expect(within(panel).getByText("1111111")).toBeInTheDocument();
  });

  it("warns that the last good version is in use and lists each problem as file:line", async () => {
    renderJob("/jobs/deploy-portal?tab=definition");
    const panel = await definitionPanel();
    const note = within(panel)
      .getByText(/last good version/i)
      .closest(".ui-note") as HTMLElement;
    expect(within(note).getByText(/is still in use/i)).toBeInTheDocument();
    expect(within(note).getByText("3333333")).toBeInTheDocument();
    expect(within(note).getByText("4444444")).toBeInTheDocument();
    expect(
      within(panel).getByText("deploy/yumdrake.yaml:17"),
    ).toBeInTheDocument();
    expect(
      within(panel).getByText("deploy/yumdrake.yaml:23"),
    ).toBeInTheDocument();
  });

  it("shows the reason a never-read job cannot run, without crashing", async () => {
    renderJob("/jobs/release-platform?tab=definition");
    expect(
      await screen.findByRole("heading", {
        level: 1,
        name: "release/yumdrake.yaml",
      }),
    ).toBeInTheDocument();
    const panel = await definitionPanel();
    expect(within(panel).getByRole("alert")).toHaveTextContent(
      "was not found or the connection has no access",
    );
    expect(screen.queryByText("No approval needed")).not.toBeInTheDocument();
  });

  it("says no good version exists yet, with the id and problems, for a job that never had a good read", async () => {
    const never = {
      ...mockState().jobs[3]!,
      problem_count: 1,
      sync_error: "",
      problems: [
        { file: "release/yumdrake.yaml", line: 3, message: "id is missing" },
      ],
      problems_commit: "5555555555555555555555555555555555555555",
    };
    server.use(
      http.get("/api/v1/jobs/release-platform", () => HttpResponse.json(never)),
    );
    renderJob("/jobs/release-platform?tab=definition");
    const panel = await definitionPanel();
    expect(
      within(panel).getByText(/no good version has been read yet/i),
    ).toBeInTheDocument();
    expect(panel).not.toHaveTextContent("last good version");
    expect(
      within(panel).getByText("release/yumdrake.yaml:3"),
    ).toBeInTheDocument();
    expect(within(panel).getByText("5555555")).toBeInTheDocument();
    expect(screen.getByText("release-platform")).toBeInTheDocument();
  });

  it("lists warnings as warnings, without saying the newest commit has problems", async () => {
    const warned = {
      ...mockState().jobs[0]!,
      problems: [
        {
          file: "deploy/yumdrake.yaml",
          line: 9,
          message: "trigger x will be refused until y has run in staging (requires)",
          warning: true,
        },
      ],
      problems_commit: "3333333333333333333333333333333333333333",
    };
    server.use(
      http.get("/api/v1/jobs/deploy-backend", () => HttpResponse.json(warned)),
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await definitionPanel();
    expect(within(panel).getByText(/will be refused until y/)).toBeInTheDocument();
    expect(within(panel).getByText("Warning")).toBeInTheDocument();
    expect(panel).not.toHaveTextContent("has these problems");
  });

  it("shows no file block when no text is stored for the job", async () => {
    mockState().jobs[0]!.source = "";
    renderJob("/jobs/deploy-backend?tab=definition");
    await definitionPanel();
    expect(
      screen.queryByRole("region", { name: "Job file" }),
    ).not.toBeInTheDocument();
  });

  it("shows the raw YAML of the last good version", async () => {
    renderJob("/jobs/deploy-backend?tab=definition");
    const file = await screen.findByRole("region", { name: "Job file" });
    expect(file).toHaveTextContent("job: deploy-backend");
    expect(file).toHaveTextContent("labels: [prod]");
  });

  it("re-reads from GitHub and refreshes the job", async () => {
    renderJob("/jobs/deploy-backend?tab=definition");
    const button = await screen.findByRole("button", {
      name: "Re-read from GitHub",
    });
    await userEvent.click(button);
    await waitFor(() =>
      expect(
        requests.some(
          (r) =>
            r.method === "POST" &&
            r.path === "/api/v1/jobs/deploy-backend/sync",
        ),
      ).toBe(true),
    );
    await waitFor(() =>
      expect(
        requests.filter(
          (r) => r.method === "GET" && r.path === "/api/v1/jobs/deploy-backend",
        ).length,
      ).toBeGreaterThan(1),
    );
    expect(
      await screen.findByRole("button", { name: "Re-read from GitHub" }),
    ).toBeEnabled();
  });

  it("shows that the file names another folder and the job stays until the move is accepted", async () => {
    const pending = { ...mockState().jobs[0]!, pending_folder: "Sandbox" };
    server.use(
      http.get("/api/v1/jobs/deploy-backend", () => HttpResponse.json(pending)),
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await definitionPanel();
    expect(panel).toHaveTextContent(
      `The file names folder Sandbox; the job stays in ${pending.folder} until someone who may manage jobs in both folders accepts the move.`,
    );
  });

  it("shows no folder notice when the file names the folder the job is in", async () => {
    renderJob("/jobs/deploy-backend?tab=definition");
    const panel = await definitionPanel();
    expect(panel).not.toHaveTextContent("The file names folder");
  });

  it("shows a sync failure next to the button", async () => {
    failNext(
      "POST",
      "/api/v1/jobs/deploy-backend/sync",
      502,
      "upstream",
      "GitHub did not answer",
    );
    renderJob("/jobs/deploy-backend?tab=definition");
    await userEvent.click(
      await screen.findByRole("button", { name: "Re-read from GitHub" }),
    );
    expect(
      await screen.findByText("GitHub did not answer"),
    ).toBeInTheDocument();
  });

  it("hides Re-read from GitHub without manage_jobs and asks the server for nothing it would refuse", async () => {
    renderJob("/jobs/deploy-backend?tab=definition", viewerMe);
    await definitionPanel();
    expect(
      screen.queryByRole("button", { name: "Re-read from GitHub" }),
    ).not.toBeInTheDocument();
    expect(requests.some((r) => r.method === "POST")).toBe(false);
  });

  it("keeps the tab in the URL", async () => {
    const view = renderJob("/jobs/deploy-backend?tab=definition");
    await definitionPanel();
    await userEvent.click(screen.getByRole("tab", { name: "History" }));
    expect(view.location().search).toBe("?tab=history");
    expect(
      screen.getByRole("tabpanel", { name: "History" }),
    ).toBeInTheDocument();
    await userEvent.click(screen.getByRole("tab", { name: "Run" }));
    expect(view.location().search).toBe("?tab=run");
  });

  it("opens the tab named in the URL", async () => {
    renderJob("/jobs/deploy-backend?tab=run");
    expect(
      await screen.findByRole("tabpanel", { name: "Run" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Run" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
  });
});

describe("the job facts row", () => {
  const fact = (label: string) =>
    screen.getByText(label, { selector: "dt" })
      .nextElementSibling as HTMLElement;

  it("shows the last run, the success rate of finished runs, the last success and the run count", async () => {
    const runs = mockState().runs;
    const template = runs.find((run) => run.id === 109)!;
    runs.find((run) => run.id === 103)!.state = "failed";
    runs.push({ ...template, id: 300, state: "partially_succeeded" });
    // A cancelled run is newest, but it is not a finished deploy: it stays out of the rate.
    runs.push({ ...template, id: 301, state: "cancelled" });
    renderJob("/jobs/deploy-backend");
    await waitFor(() => expect(fact("Runs")).toHaveTextContent("5"));
    expect(fact("Last run")).toHaveTextContent(/^Cancelled, /);
    expect(fact("Success rate")).toHaveTextContent("50% of 4 finished runs");
    expect(fact("Last success")).toHaveTextContent(/^hetzner-01, /);
  });

  it("says so when a job has never run or nothing has finished yet", async () => {
    renderJob("/jobs/release-platform");
    await waitFor(() =>
      expect(fact("Last run")).toHaveTextContent("Never run"),
    );
    expect(fact("Success rate")).toHaveTextContent("No finished runs yet");
    expect(fact("Last success")).toHaveTextContent("None yet");
    expect(fact("Runs")).toHaveTextContent("0");
  });

  it("asks for this job's runs once, whichever tab is open", async () => {
    renderJob("/jobs/deploy-backend?tab=definition");
    await waitFor(() => expect(fact("Runs")).toHaveTextContent("3"));
    const asked = requests.filter((request) => request.path === "/api/v1/runs");
    expect(asked).toHaveLength(1);
    expect(new URLSearchParams(asked[0]!.search).get("job")).toBe("1");
  });

  it("follows a job whose job: line changed when Sync reads the new id, instead of showing not found", async () => {
    server.use(
      http.post("/api/v1/jobs/deploy-backend/sync", async ({ request }) => {
        const job = mockState().jobs[0]!;
        job.job_id = "deploy-backend-renamed";
        const detail = await (
          await fetch(
            new URL("/api/v1/jobs/deploy-backend-renamed", request.url),
          )
        ).json();
        return HttpResponse.json(detail);
      }),
    );
    const view = renderJob("/jobs/deploy-backend?tab=definition");
    await userEvent.click(
      await screen.findByRole("button", { name: "Re-read from GitHub" }),
    );
    await waitFor(() =>
      expect(view.location().pathname).toBe("/jobs/deploy-backend-renamed"),
    );
    expect(view.location().search).toBe("?tab=definition");
    expect(
      await screen.findByRole("heading", {
        level: 1,
        name: "Backend and microservices",
      }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("heading", { name: "Job not found" }),
    ).not.toBeInTheDocument();
  });
});
