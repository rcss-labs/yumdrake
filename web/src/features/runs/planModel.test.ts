import { describe, expect, it } from "vitest";
import { plansFixture, runIds } from "../../test/fixtures";
import type { PlanService, RunLeg, RunStep } from "../../api/types";
import type { PlanStep, PlannedEKS, PlannedHelm, PlannedK8s } from "../../api/types";
import { batchPlanText, describeStep, failedChecks, fallbackItems, formatBytes, taskNotes } from "./planModel";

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
    retry_attempts: 0,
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

describe("formatBytes", () => {
  it("uses the largest unit that keeps the number small", () => {
    expect(formatBytes(9)).toBe("9 B");
    expect(formatBytes(1536)).toBe("1.5 KB");
    expect(formatBytes(19_188_736)).toBe("18.3 MB");
  });
});

describe("describeStep", () => {
  const step = (over: Partial<PlanStep>): PlanStep => ({ name: "s", use: "s3-action", ...over });

  it.each([
    [
      "words a get of one object with its size and ETag",
      step({
        do: "get",
        from: "s3://builds/1.2.3/site.zip",
        from_account: "555566667777",
        to: "in",
        source: { prefix: false, count: 1, total_size: 9, objects: [{ key: "1.2.3/site.zip", etag: "abc", size: 9 }] },
      }),
      'Copy s3://builds/1.2.3/site.zip (read with account 555566667777) into the workspace as "in"',
      ['1 object, 9 B, ETag "abc"'],
    ],
    [
      "words a get of a prefix with its count and total size",
      step({ do: "get", from: "s3://builds/1.2.3/", to: "in", source: { prefix: true, count: 42, total_size: 19_188_736 } }),
      undefined,
      ["42 objects, 18.3 MB under s3://builds/1.2.3/"],
    ],
  ] as [string, PlanStep, string | undefined, string[]][])("%s", (_name, getStep, headline, details) => {
    const words = describeStep(getStep);
    if (headline !== undefined) expect(words.headline).toBe(headline);
    expect(words.details).toEqual(details);
  });

  it("words a put and keeps the account of the destination", () => {
    expect(describeStep(step({ do: "put", from: "dist", to: "s3://site-bucket/live/", to_account: "666677778888" })).headline).toBe(
      'Copy workspace "dist" to s3://site-bucket/live/ (written with account 666677778888)',
    );
  });

  it("puts what a delete removes in the emphasised part, with the limit", () => {
    const words = describeStep(
      step({ do: "delete", target: "s3://site-bucket/old/", account: "111122223333", max_objects: 10, matched: { count: 4, total_size: 40 } }),
    );
    expect(words.headline).toBe("Delete s3://site-bucket/old/ with account 111122223333");
    expect(words.emphasis).toBe("4 objects, 40 B (at most 10)");
  });

  it.each([
    [
      "words a slack message with its channel and the filled-in text",
      { text: "site 1.2.3 is going to prod" },
      'Post to #support: "site 1.2.3 is going to prod"',
      true,
    ],
    [
      "shows the readable text of a slack message, not the escaped one that is sent",
      { text: "hi &lt;!channel&gt;", text_shown: "hi <!channel>" },
      'Post to #support: "hi <!channel>"',
      false,
    ],
  ] as [string, Partial<PlanStep>, string, boolean][])("%s", (_name, text, headline, noDetails) => {
    const words = describeStep(step({ use: "slack-message", channel: "#support", ...text }));
    expect(words.headline).toBe(headline);
    if (noDetails) expect(words.details).toEqual([]);
  });

  it("adds how a step may be tried again to what it says", () => {
    const words = describeStep(step({ use: "verify", url: "https://x.example.com", retry: { attempts: 3, wait: 30e9 } }));
    expect(words.details).toEqual(["If it fails it is tried up to 3 times in all, waiting 30 seconds before each new try."]);
    const noWait = describeStep(step({ use: "verify", url: "https://x.example.com", retry: { attempts: 2, wait: 0 } }));
    expect(noWait.details).toEqual(["If it fails it is tried up to 2 times in all, without waiting."]);
  });

  it("says a step that may fail does not fail the run", () => {
    const words = describeStep(step({ use: "verify", url: "https://x.example.com", allow_failure: true }));
    expect(words.details).toEqual(["If it fails the run goes on, and the steps that need it run anyway."]);
    expect(describeStep(step({ use: "verify", url: "https://x.example.com" })).details).toEqual([]);
  });

  it("says which fields are filled in during the run, and shows the value of an output as the placeholder it is", () => {
    const words = describeStep(
      step({ use: "slack-message", channel: "#d", text: "built {steps.build.bundle} {{kept}}", fill_in: ["text"] }),
    );
    expect(words.details).toContain("text: filled in during the run");
    expect(words.headline).toBe('Post to #d: "built {steps.build.bundle} {kept}"');
    const run = describeStep(
      step({ use: "run-code", image: "x", env: { HASH: "{steps.build.bundle}", PLAIN: "a" }, fill_in: ["env HASH"] }),
    );
    expect(run.details).toContain("env HASH: filled in during the run");
    expect(run.details).toContain("HASH={steps.build.bundle}");
    const task = describeStep(
      step({ use: "ecs-run-task", container: "app", command: ["a", "{steps.build.bundle}", "{{x}}"], fill_in: ["command[1]", "command[2]"] }),
    );
    expect(task.headline).toContain('["a","{steps.build.bundle}","{x}"]');
    expect(run.details.filter((line) => line.includes("filled in"))).toHaveLength(1);
    const none = describeStep(step({ use: "slack-message", channel: "#d", text: "hi" }));
    expect(none.details.join()).not.toContain("filled in during the run");
  });

  it("words a git checkout with the ref, the shortened commit it resolved to and the workspace folder", () => {
    const words = describeStep(
      step({ use: "git-checkout", repo: "example-org/example-app", ref: "release/1.2", commit: "0123456789abcdef0123456789abcdef01234567", to: "app" }),
    );
    expect(words.headline).toBe('Check out example-org/example-app at release/1.2 into the workspace as "app"');
    expect(words.details).toEqual(["Commit 0123456789ab: the run builds exactly this commit, even if the branch moves before it starts."]);
  });

  it("words ecr-promote with the source, the destination, the shortened digest and the size, and says what stays as it is", () => {
    const base = {
      use: "ecr-promote",
      from: "apps/api",
      from_account: "555566667777",
      from_region: "eu-central-1",
      to: "111122223333.dkr.ecr.eu-west-1.amazonaws.com/api",
      digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
      bytes: 3 * 1024 * 1024,
    };
    const copy = describeStep(step({ ...base, outcome: "copy", tag: "stable" }));
    expect(copy.headline).toBe(
      "Copy apps/api (read with account 555566667777, region eu-central-1) into 111122223333.dkr.ecr.eu-west-1.amazonaws.com/api",
    );
    expect(copy.emphasis).toBe("Image sha256:0123456789ab, 3.0 MB: will be copied");
    expect(copy.details).toEqual([
      "The tag stable is put on it too.",
      "The images already in the repository are never removed, and the version tag is never overwritten.",
      "Not covered by Restore.",
    ]);
    const there = describeStep(step({ ...base, outcome: "already there" }));
    expect(there.emphasis).toBe("Image sha256:0123456789ab, 3.0 MB: already there");
    expect(there.details).not.toContain("The tag stable is put on it too.");
  });

  it("lists every extra region of ecr-promote and what happens there", () => {
    const base = {
      use: "ecr-promote",
      from: "apps/api",
      from_account: "555566667777",
      from_region: "eu-central-1",
      to: "111122223333.dkr.ecr.eu-west-1.amazonaws.com/api",
      digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
      bytes: 3 * 1024 * 1024,
      outcome: "copy",
      tag: "stable",
    };
    const words = describeStep(
      step({
        ...base,
        regions: [
          { region: "us-east-1", to: "111122223333.dkr.ecr.us-east-1.amazonaws.com/api", outcome: "copy" },
          {
            region: "ap-south-1",
            to: "111122223333.dkr.ecr.ap-south-1.amazonaws.com/api",
            outcome: "already there",
            tag_was: "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
          },
        ],
      }),
    );
    expect(words.details).toEqual([
      "The tag stable is put on it too.",
      "Also copied into 111122223333.dkr.ecr.us-east-1.amazonaws.com/api (us-east-1): will be copied",
      "Also copied into 111122223333.dkr.ecr.ap-south-1.amazonaws.com/api (ap-south-1): already there; tag stable moves from sha256:fedcba987654",
      "The images already in the repository are never removed, and the version tag is never overwritten.",
      "Not covered by Restore.",
    ]);
    expect(words.headline).toBe(
      "Copy apps/api (read with account 555566667777, region eu-central-1) into 111122223333.dkr.ecr.eu-west-1.amazonaws.com/api",
    );
    expect(words.emphasis).toBe("Image sha256:0123456789ab, 3.0 MB: will be copied");
  });

  it("words an ecr-promote scan gate and lists its findings as a table", () => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        from: "apps/api",
        from_account: "555566667777",
        from_region: "eu-central-1",
        to: "111122223333.dkr.ecr.eu-west-1.amazonaws.com/api",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 3 * 1024 * 1024,
        outcome: "copy",
        scan: {
          gate: {
            fail_on: "critical",
            approve_on: "high",
            approve: { groups: ["security", "platform"], users: ["ana@example.com"] },
            required: 2,
            wait: 90 * 60e9,
            allow_unscanned: false,
          },
          status: "complete",
          verdict: "fail",
          reason: "2 critical findings reach the gate",
          counts: { high: 5, critical: 2, low: 0 },
          findings: [
            { cve: "CVE-2024-1", severity: "critical", package: "openssl", version: "3.0.1", fixed_version: "3.0.2" },
            { cve: "CVE-2024-2", severity: "high", package: "zlib", fixed_version: "" },
          ],
        },
      }),
    );
    expect(words.details).toEqual([
      "Scan gate: fails on critical or worse; asks groups security, platform and users ana@example.com (2 approvals) for approval on high or worse; waits up to 1 hour 30 minutes for a scan; an unscanned image fails",
      "Scan: 2 critical findings reach the gate (2 critical, 5 high)",
      "The images already in the repository are never removed, and the version tag is never overwritten.",
      "Not covered by Restore.",
    ]);
    expect(words.table).toEqual({
      columns: ["CVE", "Severity", "Package", "Fixed in"],
      rows: [
        ["CVE-2024-1", "critical", "openssl 3.0.1", "3.0.2"],
        ["CVE-2024-2", "high", "zlib", "no fix known"],
      ],
    });
  });

  it("says an ecr-promote image is not scanned yet", () => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
        scan: { gate: { fail_on: "high", allow_unscanned: false }, status: "pending" },
      }),
    );
    expect(words.details).toEqual([
      "Scan gate: fails on high or worse; an unscanned image fails",
      "Not scanned yet: the leg waits for the scan.",
      "The images already in the repository are never removed, and the version tag is never overwritten.",
      "Not covered by Restore.",
    ]);
    expect(words.table).toBeUndefined();
  });

  it("says how many ecr-promote findings are left out", () => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
        scan: {
          gate: { fail_on: "critical", allow_unscanned: false },
          status: "complete",
          verdict: "pass",
          reason: "no finding reaches the gate",
          counts: { medium: 4 },
          findings: [{ cve: "CVE-2024-9", severity: "medium" }],
          truncated: 3,
        },
      }),
    );
    expect(words.details).toContain("3 more findings are not listed.");
    expect(words.details).toContain("Scan: no finding reaches the gate (4 medium)");
    expect(words.table).toEqual({
      columns: ["CVE", "Severity", "Package", "Fixed in"],
      rows: [["CVE-2024-9", "medium", "", "no fix known"]],
    });
  });

  it("words an unscanned image that the gate allows", () => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
        scan: { gate: { fail_on: "high", allow_unscanned: true }, status: "unscanned", verdict: "pass", reason: "not scanned (UNSUPPORTED_IMAGE: …); allowed by allow_unscanned" },
      }),
    );
    expect(words.details).toEqual([
      "Scan gate: fails on high or worse; an unscanned image is allowed",
      "Scan: not scanned (UNSUPPORTED_IMAGE: …); allowed by allow_unscanned (no findings)",
      "The images already in the repository are never removed, and the version tag is never overwritten.",
      "Not covered by Restore.",
    ]);
  });

  it.each([
    [
      "complete",
      { status: "complete" as const },
      "Signed by arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images: ECR's signing record is COMPLETE.",
    ],
    [
      "pending",
      { status: "pending" as const, wait: 600_000_000_000 },
      "ECR is still signing the image for arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images; the leg waits up to 10 minutes.",
    ],
    [
      "failed",
      { status: "failed" as const, reason: "FAILED (SigningError): the signer rejected the image" },
      "Not signed by arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images: FAILED (SigningError): the signer rejected the image.",
    ],
    [
      "missing",
      { status: "missing" as const, reason: "no signing record for this profile" },
      "Not signed by arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images: no signing record for this profile.",
    ],
  ])("words each ecr-promote signing status, %s, before the scan gate", (_status, signing, line) => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
        signing: { profile: "arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images", ...signing },
        scan: { gate: { fail_on: "high", allow_unscanned: false }, status: "complete", verdict: "pass", reason: "no finding reaches the gate" },
      }),
    );
    expect(words.details).toContain(line);
    expect(words.details.indexOf(line)).toBeLessThan(words.details.indexOf("Scan gate: fails on high or worse; an unscanned image fails"));
  });

  it("says ecr-promote scan findings were not read when the plan has no status", () => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
        scan: { gate: { fail_on: "high", allow_unscanned: false } },
      }),
    );
    expect(words.details).toContain("Scan findings were not read (see the plan's checks).");
    expect(words.details.some((detail) => detail.startsWith("Scan:  "))).toBe(false);
  });

  it("says the signing record was not read when the plan has no status", () => {
    const profile = "arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images";
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
        signing: { profile },
      }),
    );
    expect(words.details).toContain(`Signing record of ${profile} was not read (see the plan's checks).`);
  });

  it("leaves out the approval count when one approver is required", () => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
        scan: {
          gate: { fail_on: "critical", approve_on: "high", approve: { users: ["ana@example.com"] }, required: 1, allow_unscanned: false },
          status: "complete",
          verdict: "pass",
          reason: "no finding reaches the gate",
        },
      }),
    );
    expect(words.details[0]).toContain("asks users ana@example.com for approval on high or worse");
    expect(words.details[0]).not.toContain("(1 approvals)");
  });

  it("says a pending signing record is waited for when the plan has no wait", () => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
        signing: { profile: "arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images", status: "pending" },
      }),
    );
    expect(words.details).toContain(
      "ECR is still signing the image for arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images; the leg waits for it.",
    );
  });

  it("drops the final period of a signing reason before closing the sentence", () => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
        signing: { profile: "arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images", status: "missing", reason: "no signing record for this profile." },
      }),
    );
    expect(words.details).toContain(
      "Not signed by arn:aws:signer:eu-central-1:111122223333:/signing-profiles/images: no signing record for this profile.",
    );
  });

  it("says nothing about signing when ecr-promote has no signed_by", () => {
    const words = describeStep(
      step({
        use: "ecr-promote",
        digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        bytes: 1024,
        outcome: "copy",
      }),
    );
    expect(words.details.some((detail) => /sign/i.test(detail))).toBe(false);
  });

  it("words run-code with the shortened code hash, the env as resolved and where the code is shown", () => {
    const words = describeStep(
      step({ use: "run-code", image: "node:22", path: "web", keep: ["dist", "logs"], env: { MODE: "prod" }, code_sha256: "0123456789abcdef0123" }),
    );
    expect(words.headline).toBe('Run node:22 in "web", keep dist, logs');
    expect(words.details).toEqual(["MODE=prod", "code sha256 0123456789ab", "The code is shown in the job definition."]);
    expect(describeStep(step({ use: "run-code", image: "node:22" })).headline).toBe("Run node:22 in the workspace root");
  });

  it("words a minimal terragrunt-plan with the rows that are always there and no repository, commit or optional rows", () => {
    const words = describeStep(
      step({
        name: "plan",
        use: "terragrunt-plan",
        terragrunt: {
          from: "app",
          path: "prod/net",
          run_in: "fargate",
          image: "registry.example.com/tg@sha256:0123456789abcdef",
          cpu: 1024,
          memory: 2048,
          parallelism: 1,
          plan_timeout: 600e9,
          retention: "run",
        },
      }),
    );
    expect(words.headline).toBe('Plan unit "prod/net" in "app"');
    expect(words.details).toEqual([
      "Folder: app",
      "Units: prod/net",
      "Run location: fargate",
      "Image: registry.example.com/tg@sha256:0123456789abcdef",
      "Size: cpu 1024, memory 2048",
      "Timeouts: plan 10 minutes",
      "Plan files: deleted at the end of the run",
    ]);
  });

  it("words a terragrunt-apply of every unit with its repository and commit, parallelism, destroy, outputs and when plan files go", () => {
    const words = describeStep(
      step({
        name: "apply",
        use: "terragrunt-apply",
        terragrunt: {
          from: "infra",
          repo: "rcss-labs/infra",
          commit: "0123456789abcdef0123",
          path: "prod",
          all: true,
          run_in: "fargate",
          region: "eu-west-1",
          image: "registry.example.com/tg@sha256:0123456789abcdef",
          cpu: 2048,
          memory: 4096,
          parallelism: 4,
          plan_timeout: 600e9,
          apply_timeout: 1800e9,
          approval_timeout: 86400e9,
          allow_destroy: true,
          outputs: ["vpc_id", "subnet_ids"],
          retention: "leg",
        },
      }),
    );
    expect(words.headline).toBe('Apply every unit under "prod" in "infra"');
    expect(words.details).toEqual([
      "Repository: rcss-labs/infra at 0123456789ab",
      "Folder: infra",
      "Units: prod (every unit under it)",
      "Run location: fargate, region eu-west-1",
      "Image: registry.example.com/tg@sha256:0123456789abcdef",
      "Size: cpu 2048, memory 4096",
      "Parallelism: 4 at a time",
      "Timeouts: plan 10 minutes, apply 30 minutes",
      "Approval timeout: 24 hours",
      "Destroy: allowed",
      "Outputs: vpc_id, subnet_ids",
      "Plan files: deleted at the end of the step",
    ]);
  });

  it("words a terragrunt step without pinned settings the way the CLI does, not with empty names", () => {
    const words = describeStep(step({ use: "terragrunt-apply", terragrunt: undefined }));
    expect(words.headline).toBe("The plan pinned no settings for this step");
    expect(words.details).toEqual([]);
  });

  it("says refused for a destroy that is not allowed and no changes for a plan that expects none", () => {
    const pinned = { from: "app", path: ".", run_in: "fargate", image: "x@sha256:0", cpu: 0, memory: 0, parallelism: 1, plan_timeout: 0, retention: "leg" };
    expect(describeStep(step({ use: "terragrunt-apply", terragrunt: { ...pinned, allow_destroy: false } })).details).toContain("Destroy: refused");
    const plan = describeStep(step({ use: "terragrunt-plan", terragrunt: { ...pinned, expect: "no-changes" } }));
    expect(plan.details).toContain("Expect: no changes");
    expect(plan.details).toContain("Plan files: deleted at the end of the step");
  });

  it("words s3-publish with delete yes or no, the last files and that the file list is known later", () => {
    const words = describeStep(
      step({ use: "s3-publish", from: "dist", to: "s3://site-bucket/live/", to_account: "666677778888", delete: true, last: ["*.html"] }),
    );
    expect(words.headline).toBe(
      'Publish workspace "dist" to s3://site-bucket/live/ with account 666677778888; removes files not in the new tree: yes; uploaded last: *.html',
    );
    expect(words.details).toContain("The files to change are known after the build, when the step runs.");
    expect(words.details).toContain("The files it replaces or removes are saved first, so the previous site can be put back.");
    expect(describeStep(step({ use: "s3-publish", from: "dist", to: "s3://b/live/" })).headline).toContain("removes files not in the new tree: no");
  });

  it("words a restore of a site with what goes back, what is removed and what is left alone", () => {
    const words = describeStep(
      step({
        use: "restore-publish",
        to: "s3://site-bucket/live/",
        to_account: "666677778888",
        restore: {
          source_run: 7,
          source_step: "publish",
          bucket: "site-bucket",
          prefix: "live/",
          put_back: 4,
          remove: 2,
          left_alone: 12,
          left: Array.from({ length: 12 }, (_, i) => ({ key: `f${i}.html`, reason: "changed since run #7" })),
        },
      }),
    );
    expect(words.headline).toBe("Put the site at s3://site-bucket/live/ back as run #7 found it (written with account 666677778888)");
    expect(words.emphasis).toBe("4 files put back, 2 removed, 12 left alone");
    expect(words.details).toContain("Left alone: f0.html: changed since run #7");
    expect(words.details).toContain("and 2 more files are left alone");
    expect(words.details).toContain("The files it replaces or removes are saved first, so this restore can be restored too.");
  });

  it("words an invalidation with the account inside the distribution ARN, and a verify with a url", () => {
    expect(
      describeStep(step({ use: "cf-invalidation", distribution: "arn:aws:cloudfront::999999999999:distribution/E1", paths: ["/*"] })).headline,
    ).toBe("Invalidate /* on distribution arn:aws:cloudfront::999999999999:distribution/E1 (invalidated with account 999999999999)");
    expect(describeStep(step({ use: "cf-invalidation", distribution: "E1", paths: ["/a", "/b"] })).headline).toBe("Invalidate /a, /b on distribution E1");
    expect(
      describeStep(
        step({
          use: "cf-invalidation",
          distributions: ["arn:aws:cloudfront::999999999999:distribution/E1", "arn:aws:cloudfront::111111111111:distribution/E2", "E3"],
          paths: ["/*"],
        }),
      ).headline,
    ).toBe(
      "Invalidate /* on distributions arn:aws:cloudfront::999999999999:distribution/E1 (invalidated with account 999999999999), arn:aws:cloudfront::111111111111:distribution/E2 (invalidated with account 111111111111), E3",
    );
    expect(describeStep(step({ use: "verify", url: "https://example.org", expect_status: 200, expect_text: "ok" })).headline).toBe(
      'Check that https://example.org answers 200 and contains "ok"',
    );
  });

  it("words a verify step that took its address from the service's health block", () => {
    expect(describeStep(step({ use: "verify", health: true, url: "https://api.dev-02.example.com/health", expect_status: 200, expect_text: "ok" })).headline).toBe(
      "Check the health address https://api.dev-02.example.com/health answers 200 and contains \"ok\"",
    );
    expect(describeStep(step({ use: "verify", health: true, url: "https://x.example.com/h" })).headline).toBe("Check the health address https://x.example.com/h answers");
  });

  it("says when the plan could not read what the step works on", () => {
    expect(describeStep(step({ do: "get", from: "s3://b/k", unreadable: true })).unreadable).toBe(
      "The plan could not read what this step works on; see the failed checks.",
    );
  });

  it("words an ec2-action with a line per instance and says Restore does not cover it", () => {
    const words = describeStep(
      step({
        use: "ec2-action",
        do: "stop",
        instances: [
          { id: "i-0abc", name: "jumphost-1", state: "running" },
          { id: "i-0abd", name: "jumphost-2", state: "running" },
          { id: "i-0abe", state: "stopped" },
        ],
      }),
    );
    expect(words.headline).toBe("Stop 3 EC2 instances");
    expect(words.details).toEqual(["i-0abc jumphost-1, running", "i-0abd jumphost-2, running", "i-0abe, stopped", "Not covered by Restore."]);
    expect(describeStep(step({ use: "ec2-action", do: "reboot", instances: [{ id: "i-0abc", state: "running" }] })).headline).toBe("Reboot 1 EC2 instance");
  });

  it("describes an ssm-command step", () => {
    const instances = [
      { id: "i-0abc", name: "jump-1", state: "running", platform: "Linux", ping_status: "Online" },
      { id: "i-0abd", name: "jump-2", state: "running", platform: "Linux", ping_status: "ConnectionLost" },
      { id: "i-0abe", state: "stopped" },
    ];
    const words = describeStep(
      step({
        use: "ssm-command",
        instances,
        shell: "echo one\necho two",
        env: { RELEASE: "{version}" },
        max_concurrency: 1,
        command_timeout: 10 * 60e9,
      }),
    );
    expect(words.headline).toBe("Run a command on 3 EC2 instances");
    expect(words.details).toEqual([
      "i-0abc jump-1, running, Linux, Online",
      "i-0abd jump-2, running, Linux, ConnectionLost",
      "i-0abe, stopped, not managed by Systems Manager",
      "echo one",
      "echo two",
      "RELEASE={version}",
      "1 at a time",
      "timeout 10 minutes",
      "Longest time: 33 minutes",
      "Runs as root on each instance. Not restorable.",
    ]);
    expect(describeStep(step({ use: "ssm-command", instances: [{ id: "i-0abc", state: "running" }], shell: "uptime" })).headline).toBe(
      "Run a command on 1 EC2 instance",
    );
  });

  it("gives the longest time in waves of max_concurrency instances", () => {
    const words = describeStep(
      step({
        use: "ssm-command",
        instances: [
          { id: "i-0abc", state: "running" },
          { id: "i-0abd", state: "running" },
          { id: "i-0abe", state: "running" },
        ],
        shell: "uptime",
        max_concurrency: 2,
        command_timeout: 10 * 60e9,
      }),
    );
    expect(words.details).toContain("2 at a time");
    expect(words.details).toContain("Longest time: 22 minutes");
  });

  it("words each asg-action with the sizes now, the recorded ones or the new ones", () => {
    const group = { name: "workers-dev", min: 1, max: 4, desired: 2 };
    const headline = (over: Partial<PlanStep>) => describeStep(step({ use: "asg-action", groups: [group], ...over })).headline;
    expect(headline({ do: "stop" })).toBe("Stop Auto Scaling group workers-dev (now min 1, max 4, desired 2)");
    expect(headline({ do: "set", set: { min: 2, max: 6, desired: 4 } })).toBe("Set workers-dev to min 2, max 6, desired 4 (now min 1, max 4, desired 2)");
    expect(headline({ do: "start", groups: [{ ...group, recorded: { min: 1, max: 4, desired: 2 } }] })).toBe(
      "Start workers-dev at the recorded sizes (min 1, max 4, desired 2)",
    );
    expect(headline({ do: "start", count: 3 })).toBe("Leave workers-dev alone: nothing was recorded and it already wants 2 instances");
    expect(headline({ do: "start", count: 3, groups: [{ ...group, desired: 0, min: 0 }] })).toBe(
      "Start workers-dev with 3 instances (nothing was recorded; now min 0, max 4, desired 0)",
    );
    expect(headline({ do: "refresh" })).toBe("Refresh the instances of workers-dev");
    expect(describeStep(step({ use: "asg-action", do: "stop", groups: [group] })).details).toContain("Not covered by Restore.");
  });

  it("words an ecs-scale step with the sizes it gives and says it cannot be restored", () => {
    const words = describeStep(step({ use: "ecs-scale", set: { min: 2, desired: 6 } }));
    expect(words.headline).toBe("Set the service to min 2, desired 6");
    expect(words.details).toContain("Not covered by Restore.");
  });

  it("words an ecs-run-task step with its command as a list, the container and the revision it runs", () => {
    const base = {
      use: "ecs-run-task",
      command: ["./manage", "migrate", "--name=a b"],
      container: "app",
      task_definition: "arn:aws:ecs:eu-west-1:111122223333:task-definition/web:5",
    };
    const plain = describeStep(step(base));
    expect(plain.headline).toBe('Run ["./manage","migrate","--name=a b"] in container "app"');
    expect(plain.details).toEqual(["Runs task definition web:5 as it is now", "Not covered by Restore."]);
    const swapped = describeStep(step({ ...base, new_revision: true, image: "111122223333.dkr.ecr.eu-west-1.amazonaws.com/web@sha256:abc" }));
    expect(swapped.details[0]).toBe(
      "Runs a new revision of web:5 with image 111122223333.dkr.ecr.eu-west-1.amazonaws.com/web@sha256:abc",
    );
  });

  it("words an ecs-run-task step with an entrypoint and says a one-off revision is registered", () => {
    const base = {
      use: "ecs-run-task",
      command: ["run", "migrations"],
      entrypoint: ["poetry"],
      container: "app",
      task_definition: "arn:aws:ecs:eu-west-1:111122223333:task-definition/web:5",
    };
    expect(describeStep(step(base)).details).toEqual([
      'Entrypoint: ["poetry"]',
      "Runs a copy of web:5",
      "a one-off task definition revision is registered for this task",
      "Not covered by Restore.",
    ]);
    const swapped = describeStep(step({ ...base, new_revision: true, image: "111122223333.dkr.ecr.eu-west-1.amazonaws.com/web@sha256:abc" }));
    expect(swapped.details).toEqual([
      'Entrypoint: ["poetry"]',
      "Runs a new revision of web:5 with image 111122223333.dkr.ecr.eu-west-1.amazonaws.com/web@sha256:abc",
      "a one-off task definition revision is registered for this task",
      "Not covered by Restore.",
    ]);
  });
});

describe("describeStep for log-check", () => {
  const step = (over: Partial<PlanStep>): PlanStep => ({ name: "watch", use: "log-check", pattern: "?ERROR ?panic", watch: 300e9, ...over });
  const lines = "Up to 5 matching lines are copied into the run log, which everyone who can see the run can read.";

  it("words the limit, the watch and the pinned log group of a logs block", () => {
    const words = describeStep(
      step({ max_matches: 5, log_groups: [{ group: "/yumdrake/web", region: "eu-central-1" }] }),
    );
    expect(words.headline).toBe('Watch the log for 5 minutes and fail if more than 5 lines match "?ERROR ?panic"');
    expect(words.details).toEqual(["Log group: /yumdrake/web (eu-central-1)", lines]);
  });

  it("says any line fails the step when max is left out, and reads one line as one", () => {
    expect(describeStep(step({ pattern: "ERROR" })).headline).toBe(
      'Watch the log for 5 minutes and fail if any line matches "ERROR"',
    );
    expect(describeStep(step({ max_matches: 1 })).headline).toContain("more than 1 line match");
  });

  it("says the log groups are read from the task definition when the step starts, and what the plan saw", () => {
    const seen = describeStep(
      step({
        logs_from_task_definition: true,
        log_groups: [
          { group: "/ecs/web", region: "eu-west-1" },
          { group: "/ecs/proxy", region: "eu-central-1" },
        ],
      }),
    );
    expect(seen.details).toEqual([
      "Log groups: those of the service's task definition, read when the step starts",
      "Found there now: /ecs/web (eu-west-1), /ecs/proxy (eu-central-1)",
      lines,
    ]);
    const none = describeStep(step({ logs_from_task_definition: true }));
    expect(none.details[1]).toBe("None found there now; the step fails if there is still none when it starts");
  });
});

describe("describeStep for the lambda steps", () => {
  const step = (over: Partial<PlanStep>): PlanStep => ({ name: "s", use: "lambda-deploy", ...over });
  const lambda = { function: "orders-fn", region: "eu-west-1", package_type: "Zip", code_sha256: "abc=", alias: "live", alias_version: "7", restorable: true };

  it.each<[string, () => void]>([
    [
      "words a deploy from S3 with the pin, the alias and what Restore does",
      () => {
        const words = describeStep(
          step({
            from: "s3://builds/orders/1.zip",
            lambda,
            source: { prefix: false, count: 1, total_size: 10, objects: [{ key: "orders/1.zip", etag: '"e"', version_id: "v9", size: 10 }] },
          }),
        );
        expect(words.headline).toBe("Deploy s3://builds/orders/1.zip to function orders-fn in eu-west-1");
        expect(words.details).toEqual([
          "Source pinned to version v9.",
          "The function holds code hash abc= now.",
          "A version is published and alias live is moved from version 7 to it. Restore points the alias back.",
        ]);
      },
    ],
    [
      "words a deploy of a workspace folder and of an image",
      () => {
        expect(describeStep(step({ from: "src/dist", lambda })).details[0]).toBe("The folder is zipped when the step runs; a package sent directly may be at most 50 MB.");
        const image = describeStep(step({ lambda: { ...lambda, package_type: "Image", image: "repo@sha256:abc" } }));
        expect(image.headline).toBe("Deploy container image repo@sha256:abc to function orders-fn in eu-west-1");
      },
    ],
  ])("%s", (_name, check) => check());

  it("says a deploy with no alias cannot be restored", () => {
    const words = describeStep(step({ from: "src/dist", lambda: { ...lambda, alias: undefined, alias_version: undefined, restorable: false } }));
    expect(words.details).toContain("No alias: a version is published but no alias is moved, and the step cannot be restored.");
    expect(words.details.join(" ")).not.toMatch(/Restore points/);
  });

  it("words an invoke with its payload, qualifier and expected text, and says it is never repeated", () => {
    const words = describeStep(
      step({ use: "lambda-invoke", payload: '{"a":1}', qualifier: "live", expect_text: "ok", lambda: { function: "orders-fn", region: "eu-west-1", restorable: false } }),
    );
    expect(words.headline).toBe("Call function orders-fn:live in eu-west-1");
    expect(words.details).toEqual([
      'Payload: {"a":1}',
      'The answer must contain "ok".',
      "A function error fails the step. The call is never repeated, and Restore does not cover it.",
    ]);
  });

  it("words an http-request with what is sent, what is expected and that it is sent once", () => {
    const words = describeStep(
      step({
        use: "http-request",
        method: "POST",
        url: "https://status.example.com/api/maintenance",
        headers: { "X-Source": "yumdrake-prod", "X-Alpha": "1" },
        secrets: [{ env: "Authorization", name: "status_page_token", arn: "arn:aws:secretsmanager:eu-west-1:111111111111:secret:x" }],
        body: '{"state":"started"}',
        expect_status: 201,
        expect_text: "ok",
      }),
    );
    expect(words.headline).toBe("POST https://status.example.com/api/maintenance");
    expect(words.details).toEqual([
      "X-Alpha: 1",
      "X-Source: yumdrake-prod",
      "Authorization ← secret status_page_token",
      'Body: {"state":"started"}',
      'Expected: status 201 and the answer contains "ok".',
      "Sent once; an unanswered request is never repeated.",
      "It cannot be restored: to undo it, write the opposite request in on_failure.",
    ]);
  });

  const requestOnce = "Sent once; an unanswered request is never repeated.";
  const requestNotRestorable = "It cannot be restored: to undo it, write the opposite request in on_failure.";
  const get = { use: "http-request", method: "GET", url: "https://x.example.com/w" };
  it.each([
    [
      "words an http-request with no body or headers",
      { ...get, method: "DELETE", expect_status: 200 },
      { exact: ["No body is sent.", "Expected: status 200.", requestOnce, requestNotRestorable] },
    ],
    [
      "shows a filled-in body with its output exactly as it will be sent",
      { ...get, method: "PUT", body: '{"id":"{steps.build.id}"}', fill_in: ["body"], expect_status: 200 },
      { contains: ['Body: {"id":"{steps.build.id}"}', "body: filled in during the run"] },
    ],
    [
      "keeps every brace of a nested body that reads an output",
      { ...get, method: "POST", body: '{"a":{"id":"{steps.b.id}"}}', fill_in: ["body"], expect_status: 200 },
      { contains: ['Body: {"a":{"id":"{steps.b.id}"}}'] },
    ],
    ["says status 200 when an http-request sets no expect_status", get, { contains: ["Expected: status 200."] }],
    [
      "quotes the expected text as a JSON string",
      { ...get, expect_status: 200, expect_text: 'say "ok"' },
      { contains: ['Expected: status 200 and the answer contains "say \\"ok\\"".'] },
    ],
  ] as [string, Partial<PlanStep>, { exact?: string[]; contains?: string[] }][])("%s", (_name, over, expected) => {
    const details = describeStep(step(over)).details;
    if (expected.exact) expect(details).toEqual(expected.exact);
    for (const line of expected.contains ?? []) expect(details).toContain(line);
  });

  it.each<[string, () => void]>([
    [
      "words a switch of an origin, one that changes nothing and its restore",
      () => {
        const arn = "arn:aws:cloudfront::999999999999:distribution/E1";
        const words = describeStep(
          step({ use: "cf-origin", distribution: arn, cf_origin: { behaviour: "/app/*", now: "blue", target: "green", etag: "E2" } }),
        );
        expect(words.headline).toBe(`Switch behaviour /app/* of distribution ${arn} (changed with account 999999999999) from origin blue to origin green`);
        expect(words.details.join(" ")).toContain("Restore points it back");
        const same = describeStep(
          step({ use: "cf-origin", distribution: arn, cf_origin: { behaviour: "default", now: "green", target: "green", etag: "E2", unchanged: true } }),
        );
        expect(same.headline).toBe('The behaviour already uses origin "green"; the step changes nothing');
        const restore = describeStep(
          step({ use: "restore-cf-origin", distribution: arn, restore_cf_origin: { source_run: 7, source_step: "switch", behaviour: "/app/*", back_to: "blue", set_origin: "green", etag: "E3" } }),
        );
        expect(restore.headline).toBe(`Point behaviour /app/* of distribution ${arn} back at origin blue`);
        expect(restore.details).toEqual(["Run #7 switched it to origin green.", "If somebody switched it since, it is left as it is."]);
      },
    ],
    [
      "says origin group beside an id that is one",
      () => {
        const arn = "arn:aws:cloudfront::999999999999:distribution/E1";
        const words = describeStep(
          step({ use: "cf-origin", distribution: arn, cf_origin: { behaviour: "default", now: "og-blue", target: "green", etag: "E2", now_group: true } }),
        );
        expect(words.headline).toContain("from origin og-blue (origin group) to origin green");
        const back = describeStep(
          step({ use: "restore-cf-origin", distribution: arn, restore_cf_origin: { source_run: 7, source_step: "s", behaviour: "default", back_to: "og-blue", set_origin: "green", etag: "E3", back_to_group: true } }),
        );
        expect(back.headline).toContain("back at origin og-blue (origin group)");
      },
    ],
  ])("%s", (_name, check) => check());

  it.each<[string, () => void]>([
    [
      "words a workflow start with the repository, ref and filled-in inputs, and says it is never started twice",
      () => {
        const words = describeStep(
          step({ use: "github-workflow", repo: "example-org/e2e", workflow: "smoke.yml", ref: "release/1.2", inputs: { version: "1.2.3", env: "prod" } }),
        );
        expect(words.headline).toBe("Start workflow smoke.yml of example-org/e2e at release/1.2 and wait for its run");
        expect(words.details).toEqual([
          "Inputs: env=prod, version=1.2.3",
          "Only a run that ends in success passes. A start that got no answer is never sent again, and Restore does not cover it.",
        ]);
      },
    ],
    [
      "words a workflow start without inputs",
      () => {
        const words = describeStep(step({ use: "github-workflow", repo: "example-org/e2e", workflow: "smoke.yml", ref: "main" }));
        expect(words.details[0]).toBe("No inputs.");
      },
    ],
  ])("%s", (_name, check) => check());

  it("words a restore of an alias and says it leaves a moved alias alone", () => {
    const words = describeStep(
      step({ use: "restore-lambda", restore_lambda: { source_run: 7, source_step: "deploy", function: "orders-fn", region: "eu-west-1", alias: "live", back_to: "7", set_version: "8" } }),
    );
    expect(words.headline).toBe("Point alias live of orders-fn back at version 7");
    expect(words.details).toEqual(["Run #7 moved it to version 8.", "If somebody moved the alias since, it is left as it is."]);
  });

  it("says a restore puts the split back when the alias had one", () => {
    const words = describeStep(
      step({
        use: "restore-lambda",
        restore_lambda: { source_run: 7, source_step: "shift", function: "orders-fn", region: "eu-west-1", alias: "live", back_to: "41", set_version: "42", back_to_weights: { "40": 0.1 } },
      }),
    );
    expect(words.details).toEqual([
      "Run #7 moved it to version 42.",
      "Puts the split back too: version 40 at 10%.",
      "If somebody moved the alias since, it is left as it is.",
    ]);
  });

  it("words a lambda-alias that points the alias at a version and says what it was on", () => {
    const words = describeStep(step({ use: "lambda-alias", lambda: { ...lambda, alias: "live", alias_version: "41", target_version: "42" } }));
    expect(words.headline).toBe("Points alias live of orders-fn at version 42 (now 41)");
    expect(words.details).toEqual([]);
  });

  it("says a lambda-alias that already points at the version changes nothing", () => {
    const words = describeStep(
      step({ use: "lambda-alias", lambda: { ...lambda, alias: "live", alias_version: "42", target_version: "42", in_place: true } }),
    );
    expect(words.headline).toBe("Alias live of orders-fn already points at version 42; nothing to change");
  });

  it("says a lambda-alias that resets a split takes the weights off and that Restore puts them back", () => {
    const words = describeStep(
      step({
        use: "lambda-alias",
        lambda: { ...lambda, alias: "live", alias_version: "41", target_version: "42", alias_weights: { "40": 0.1, "39": 0.25 } },
      }),
    );
    expect(words.headline).toBe("Points alias live of orders-fn at version 42 (now 41)");
    expect(words.details).toEqual([
      "The split (version 39 at 25%, version 40 at 10%) is reset, and all traffic goes to version 42. Restore puts the split back.",
    ]);
  });

  it("words a lambda-shift from the version it has to the one it shifts to, and to the deploy step's version when it has none yet", () => {
    expect(
      describeStep(step({ use: "lambda-shift", lambda: { ...lambda, alias: "live", alias_version: "41", target_version: "42" } })).headline,
    ).toBe("Shifts alias live of orders-fn from version 41 to version 42");
    expect(
      describeStep(step({ use: "lambda-shift", lambda: { ...lambda, alias: "live", alias_version: "41", target_version: "", target_step: "deploy" } })).headline,
    ).toBe("Shifts alias live of orders-fn from version 41 to the version of step deploy");
  });

  it("says a lambda-check reads the function or its qualifier and changes nothing", () => {
    const words = describeStep(step({ use: "lambda-check", lambda: { function: "orders-fn", region: "eu-west-1", restorable: false, qualifier: "live" } }));
    expect(words.headline).toBe("Checks orders-fn:live in eu-west-1");
    expect(words.details).toEqual(["Reads the metrics and alarms only; nothing is changed."]);
  });

  it("lists each function of a several-function lambda-alias", () => {
    const words = describeStep(
      step({
        use: "lambda-alias",
        lambdas: [
          { function: "orders-fn", region: "eu-west-1", restorable: true, alias: "live", alias_version: "7", target_version: "8" },
          { function: "billing-fn", region: "eu-west-1", restorable: true, alias: "live", alias_version: "3", target_version: "4" },
        ],
      }),
    );
    expect(words.headline).toBe("Points alias live of orders-fn at version 8 (now 7)");
    expect(words.details).toEqual(["Points alias live of billing-fn at version 4 (now 3)"]);
  });

  it("names every function of a several-function lambda-deploy and says what each alias moves", () => {
    const words = describeStep(
      step({
        from: "s3://builds/orders/1.zip",
        lambdas: [
          { function: "orders-fn", region: "eu-west-1", restorable: true, code_sha256: "abc=", alias: "live", alias_version: "7" },
          { function: "billing-fn", region: "eu-west-1", restorable: true, alias: "live", alias_version: "3" },
        ],
      }),
    );
    expect(words.headline).toBe("Deploy s3://builds/orders/1.zip to functions orders-fn, billing-fn in eu-west-1");
    expect(words.details).toEqual([
      "orders-fn holds code hash abc= now.",
      "orders-fn: publishes a version and moves alias live from 7 to it. Restore points it back.",
      "billing-fn: publishes a version and moves alias live from 3 to it. Restore points it back.",
    ]);
  });

  it("says a several-function restore puts back the split of a function whose alias had one", () => {
    const words = describeStep(
      step({
        use: "restore-lambda",
        restore_lambdas: [
          { source_run: 7, source_step: "shift", function: "orders-fn", region: "eu-west-1", alias: "live", back_to: "41", set_version: "42", back_to_weights: { "40": 0.1 } },
          { source_run: 7, source_step: "shift", function: "billing-fn", region: "eu-west-1", alias: "live", back_to: "3", set_version: "4" },
        ],
      }),
    );
    expect(words.details).toEqual([
      "orders-fn: alias live back at version 41; run #7 moved it to version 42. Puts the split back too: version 40 at 10%.",
      "billing-fn: alias live back at version 3; run #7 moved it to version 4.",
      "If somebody moved an alias since, it is left as it is.",
    ]);
  });

  it("names every function of a several-function restore-lambda", () => {
    const words = describeStep(
      step({
        use: "restore-lambda",
        restore_lambdas: [
          { source_run: 7, source_step: "deploy", function: "orders-fn", region: "eu-west-1", alias: "live", back_to: "7", set_version: "8" },
          { source_run: 7, source_step: "deploy", function: "billing-fn", region: "eu-west-1", alias: "live", back_to: "3", set_version: "4" },
        ],
      }),
    );
    expect(words.headline).toBe("Point the aliases of functions orders-fn, billing-fn back");
    expect(words.details).toEqual([
      "orders-fn: alias live back at version 7; run #7 moved it to version 8.",
      "billing-fn: alias live back at version 3; run #7 moved it to version 4.",
      "If somebody moved an alias since, it is left as it is.",
    ]);
  });
});

describe("describeStep for the terraducktel steps", () => {
  const resolved = {
    connection: "tdt-prod",
    connection_url: "https://tdt.example.com",
    workspace_id: "ws-1",
    workspace_name: "network",
  };
  const step = (use: string, terraducktel: PlanStep["terraducktel"]): PlanStep => ({ name: "net", use, terraducktel });

  it("words a plan with workspace, connection, branch, drift status and the no-changes expectation", () => {
    const words = describeStep(
      step("terraducktel-plan", { ...resolved, branch: "main", drift_status: "drifted", expect: "no-changes" }),
    );
    expect(words.headline).toBe("Plan Terraform in workspace network (ws-1)");
    expect(words.details).toEqual([
      "Connection: tdt-prod at https://tdt.example.com",
      "Branch: main",
      "Drift status: drifted",
      "The step fails if the plan has any changes.",
    ]);
  });

  it("words an apply with the destroy rule and who may approve", () => {
    const words = describeStep(
      step("terraducktel-apply", { ...resolved, approver_groups: ["platform"], approver_users: ["ann@example.com"] }),
    );
    expect(words.headline).toBe("Apply Terraform in workspace network (ws-1)");
    expect(words.details).toEqual([
      "Connection: tdt-prod at https://tdt.example.com",
      "A plan that destroys resources fails the step.",
      "Approvers: groups platform; users ann@example.com. The person who started the run never counts.",
    ]);
    const destroying = describeStep(step("terraducktel-apply", { ...resolved, allow_destroy: true }));
    expect(destroying.details).toContain("Destroying resources is allowed.");
  });

  it("warns when the workspace's state is locked, naming the holding run", () => {
    const words = describeStep(step("terraducktel-apply", { ...resolved, lock_held: true, lock_run_id: "run-9" }));
    expect(words.details).toContain("Warning: the workspace's state is locked (TerraDuckTel run run-9).");
    const unnamed = describeStep(step("terraducktel-plan", { ...resolved, lock_held: true }));
    expect(unnamed.details).toContain("Warning: the workspace's state is locked.");
    const free = describeStep(step("terraducktel-plan", resolved));
    expect(free.details.join(" ")).not.toContain("locked");
  });

  it("words a drift check with its fail_on and max_age", () => {
    const words = describeStep(
      step("terraducktel-drift", { ...resolved, drift_status: "clean", fail_on: "drifted", max_age: 6 * 3600 * 1e9 }),
    );
    expect(words.headline).toBe("Check workspace network (ws-1) for drift");
    expect(words.details).toEqual([
      "Connection: tdt-prod at https://tdt.example.com",
      "Drift status: clean",
      "The step fails if the workspace has drift.",
      "The latest drift report must be at most 6 hours old.",
    ]);
  });

  it("keeps the restore wording when a restore's plan marks the apply as not restored", () => {
    const words = describeStep({ name: "net", use: "terraducktel-apply", terraducktel: resolved, not_restored: "see run" });
    expect(words.headline).toBe("Terraform applied by net is not restored");
  });
});

describe("describeStep for terraducktel-apply in a restore", () => {
  it("says the Terraform changes are not undone and links the TerraDuckTel run", () => {
    const words = describeStep({
      name: "net",
      use: "terraducktel-apply",
      not_restored: "Terraform changes are not undone; see https://tdt.example/runs/r1",
    });
    expect(words.headline).toBe("Terraform applied by net is not restored");
    expect(words.details).toEqual(["Terraform changes are not undone; see https://tdt.example/runs/r1"]);
  });
});

describe("describeStep for rds-action", () => {
  const step = (over: Partial<PlanStep>): PlanStep => ({ name: "s", use: "rds-action", ...over });
  const orders = { id: "orders-db", kind: "instance" as const, engine: "postgres", state: "available" };

  it("words a stop with a line per database, the left-out members, the 7-day note and the Restore line", () => {
    const words = describeStep(
      step({
        do: "stop",
        databases: [
          orders,
          { id: "orders-cluster", kind: "cluster", state: "stopped" },
          { id: "reports-db", kind: "instance", engine: "mysql", state: "stopping" },
          { id: "archive-db", kind: "instance", engine: "mysql", state: "starting" },
        ],
        left_out: [{ id: "orders-1", cluster: "orders" }],
      }),
    );
    expect(words.headline).toBe("Stop 4 RDS databases");
    expect(words.details).toEqual([
      "orders-db (instance, postgres), available: will be stopped",
      "orders-cluster (cluster), stopped: already stopped; left alone",
      "reports-db (instance, mysql), stopping: already stopping; left alone",
      "archive-db (instance, mysql), starting: will be stopped once it is available",
      "orders-1 is part of cluster orders; handled through the cluster",
      "RDS starts a stopped database again by itself after 7 days; run this job at least weekly to keep it stopped.",
      "Not covered by Restore; a job with do: start starts the databases again.",
    ]);
  });

  it("words a start: stopped starts, stopping waits, a running database is left alone", () => {
    const words = describeStep(
      step({
        do: "start",
        databases: [
          { id: "orders-db", kind: "instance", engine: "postgres", state: "stopped" },
          { id: "reports-db", kind: "instance", engine: "mysql", state: "stopping" },
          { id: "archive-db", kind: "instance", engine: "mysql", state: "available" },
        ],
      }),
    );
    expect(words.headline).toBe("Start 3 RDS databases");
    expect(words.details).toEqual([
      "orders-db (instance, postgres), stopped: will be started",
      "reports-db (instance, mysql), stopping: will be started once it is stopped",
      "archive-db (instance, mysql), available: already running; left alone",
      "Not covered by Restore; a job with do: start starts the databases again.",
    ]);
  });

  it("words a reboot with the one-database noun and says Restore does not cover it", () => {
    const words = describeStep(step({ do: "reboot", databases: [orders] }));
    expect(words.headline).toBe("Reboot 1 RDS database");
    expect(words.details).toEqual(["orders-db (instance, postgres), available: will be rebooted", "Not covered by Restore."]);
  });

  it("words a snapshot with its name and how many Yumdrake snapshots exist, then says Restore does not cover it", () => {
    const words = describeStep(
      step({
        do: "snapshot",
        databases: [
          { ...orders, snapshot: "yumdrake-41-orders-db", snapshots: 2 },
          { id: "orders-cluster", kind: "cluster", state: "available", snapshot: "yumdrake-41-orders-cluster", snapshots: 1 },
          { id: "reports-db", kind: "instance", engine: "mysql", state: "available", snapshot: "yumdrake-41-reports-db", snapshots: 0 },
        ],
      }),
    );
    expect(words.headline).toBe("Take a snapshot of 3 RDS databases");
    expect(words.details).toEqual([
      "orders-db (instance, postgres), available: snapshot yumdrake-41-orders-db",
      "2 snapshots taken by Yumdrake exist for orders-db",
      "orders-cluster (cluster), available: snapshot yumdrake-41-orders-cluster",
      "1 snapshot taken by Yumdrake exists for orders-cluster",
      "reports-db (instance, mysql), available: snapshot yumdrake-41-reports-db",
      "Not covered by Restore.",
    ]);
  });

  it("says the plan could not read the databases when the step is unreadable", () => {
    expect(describeStep(step({ do: "stop", unreadable: true })).unreadable).toBe(
      "The plan could not read what this step works on; see the failed checks.",
    );
  });
});

describe("describeStep for the route53-record steps", () => {
  const step = (over: Partial<PlanStep>): PlanStep => ({ name: "shift", use: "route53-record", ...over });
  const zone = { zone: "Z1", zone_name: "example.com", private: false, account: "999999999999", name: "app.example.com", type: "A" };

  it("words a weight shift with every set identifier now and after, and says the others stay", () => {
    const words = describeStep(
      step({
        route53: {
          ...zone,
          mode: "weights",
          changes: [
            { before: { set_identifier: "blue", weight: 100 }, after: { set_identifier: "blue", weight: 0 } },
            { before: { set_identifier: "green", weight: 0 }, after: { set_identifier: "green", weight: 100 } },
          ],
          set_identifiers: ["blue", "green", "red"],
          others: [{ set_identifier: "red", weight: 50 }],
        },
      }),
    );
    expect(words.headline).toBe("Change the weights of record app.example.com (A) in zone example.com (Z1, public) (changed with account 999999999999)");
    expect(words.table).toEqual({
      columns: ["Set identifier", "Now", "After"],
      rows: [
        ["blue", "100", "0"],
        ["green", "0", "100"],
        ["red", "50", "unchanged"],
      ],
    });
    expect(words.details).toEqual(["Restore puts the weights back, unless somebody changed them since."]);
  });

  it("words a change of alias target from the old target to the new one", () => {
    const target = (dns: string) => ({ dns_name: dns, hosted_zone_id: "Z2", evaluate_target_health: false });
    const words = describeStep(
      step({
        route53: {
          ...zone,
          private: true,
          account: "999999999999",
          mode: "alias",
          changes: [{ before: { alias_target: target("blue.elb.example.com") }, after: { alias_target: target("green.elb.example.com") } }],
        },
      }),
    );
    expect(words.headline).toBe(
      'Change the alias target of record app.example.com (A) in zone example.com (Z1, private) (changed with account 999999999999) from "blue.elb.example.com" to "green.elb.example.com"',
    );
  });

  it.each<[string, () => void]>([
    [
      "says a weight step that changes nothing names the record, zone and account, and lists every set unchanged",
      () => {
        const words = describeStep(
          step({ route53: { ...zone, mode: "weights", unchanged: true, set_identifiers: ["blue", "green"], others: [{ set_identifier: "blue", weight: 0 }, { set_identifier: "green", weight: 100 }] } }),
        );
        expect(words.headline).toBe(
          "The record already has these weights; the step changes nothing: record app.example.com (A) in zone example.com (Z1, public) (changed with account 999999999999)",
        );
        expect(words.table).toEqual({
          columns: ["Set identifier", "Now", "After"],
          rows: [
            ["blue", "0", "unchanged"],
            ["green", "100", "unchanged"],
          ],
        });
        expect(words.details).toEqual(["Not covered by Restore."]);
      },
    ],
    [
      "says an alias step that changes nothing names the target it already has",
      () => {
        const target = { dns_name: "green.elb.example.com", hosted_zone_id: "Z2", evaluate_target_health: false };
        const words = describeStep(
          step({ route53: { ...zone, mode: "alias", unchanged: true, changes: [{ before: { alias_target: target }, after: { alias_target: target } }] } }),
        );
        expect(words.headline).toBe('The record already points at "green.elb.example.com"; the step changes nothing');
        expect(words.details).toEqual(["Not covered by Restore."]);
      },
    ],
  ])("%s", (_name, check) => check());

  it.each<[string, () => void]>([
    [
      "words a restore of a record: the run it undoes and what it puts back",
      () => {
        const words = describeStep(
          step({
            use: "restore-route53-record",
            route53: {
              ...zone,
              mode: "weights",
              changes: [
                { before: { set_identifier: "blue", weight: 0 }, after: { set_identifier: "blue", weight: 100 } },
                { before: { set_identifier: "green", weight: 100 }, after: { set_identifier: "green", weight: 0 } },
              ],
              set_identifiers: ["blue", "green"],
            },
            restore_route53: { source_run: 7, source_step: "shift" },
          }),
        );
        expect(words.headline).toBe("Put record app.example.com (A) in zone example.com (Z1, public) back as it was before run #7 (changed with account 999999999999)");
        expect(words.table).toEqual({
          columns: ["Set identifier", "Now", "After"],
          rows: [
            ["blue", "0", "100"],
            ["green", "100", "0"],
          ],
        });
        expect(words.details).toEqual(["The plan fails, and nothing is touched, if the record changed since run #7."]);
      },
    ],
    [
      "words a restore of an alias target: the target it has now, then the one it goes back to",
      () => {
        const target = (dns: string) => ({ dns_name: dns, hosted_zone_id: "Z2", evaluate_target_health: false });
        const words = describeStep(
          step({
            use: "restore-route53-record",
            route53: {
              ...zone,
              mode: "alias",
              changes: [{ before: { alias_target: target("green.elb.example.com") }, after: { alias_target: target("blue.elb.example.com") } }],
            },
            restore_route53: { source_run: 7, source_step: "shift" },
          }),
        );
        expect(words.details[0]).toBe('Points at "green.elb.example.com" now, "blue.elb.example.com" after.');
      },
    ],
  ])("%s", (_name, check) => check());
});

describe("batchPlanText", () => {
  const batched = (overrides: Partial<RunStep> = {}): RunStep => ({
    id: 7,
    name: "deploy",
    use: "ecs-deploy",
    group: "ops",
    position: 0,
    max_parallel: 0,
    retry_attempts: 0,
    batch_size: 2,
    batch_wait: 120,
    batches: 4,
    ...overrides,
  });
  const leg = (id: number, service: string, batch: number, stepId = 7): RunLeg => ({
    id,
    step_id: stepId,
    step: "deploy",
    kind: "step",
    service,
    version: "1.0.0",
    state: "pending",
    attempt: 0,
    try: 1,
    retry_at: null,
    batch,
    cancel_requested: false,
    failure_short: "",
    failure_detail: "",
    queued_at: null,
    started_at: null,
    finished_at: null,
  });
  const legsOfFourBatches = [
    leg(4, "cron", 2),
    leg(1, "api", 1),
    leg(2, "web", 1),
    leg(3, "worker", 2),
    leg(5, "mailer", 3),
    leg(6, "billing", 3),
    leg(7, "search", 4),
    leg(8, "admin", 4),
    leg(9, "other", 1, 99),
  ];
  const sentence = "If a batch does not fully succeed, the ones after it are not started.";

  it("lists each wave's services in leg order, with the wait between waves", () => {
    expect(batchPlanText(batched(), legsOfFourBatches)).toBe(
      `Runs in 4 batches of 2, waiting 2m after each: api, web · worker, cron · mailer, billing · search, admin. ${sentence}`,
    );
  });

  it("leaves the wait out when a step waits nothing between batches", () => {
    expect(batchPlanText(batched({ batch_wait: 0 }), legsOfFourBatches)).toBe(
      `Runs in 4 batches of 2: api, web · worker, cron · mailer, billing · search, admin. ${sentence}`,
    );
  });

  it("is empty for a step with one batch or none", () => {
    expect(batchPlanText(batched({ batches: 1 }), legsOfFourBatches)).toBe("");
    expect(batchPlanText(batched({ batches: 0, batch_size: 0 }), [])).toBe("");
  });
});

describe("describeStep for the helm steps", () => {
  const pinned = {
    run_in: "fargate",
    region: "eu-west-1",
    cluster: "prod-cluster",
    namespace: "shop",
    release: "web",
    chart: "oci://registry.example.com/charts/web",
    chart_kind: "oci",
    version: "1.4.2",
    image: "registry.example.com/helm@sha256:0123456789abcdef",
    helm_version: "3.16.2",
    diff_version: "3.9.11",
    cpu: 512,
    memory: 1024,
    inspect_timeout: 900e9,
    helm_timeout: 600e9,
    approval_timeout: 86400e9,
  };
  const helmStep = (use: string, helm: Partial<PlannedHelm> = {}) =>
    ({ name: "release", use, helm: { ...pinned, ...helm } }) as PlanStep;

  it("words helm-upgrade with its release, chart, run location, versions and timeouts", () => {
    const words = describeStep(helmStep("helm-upgrade"));
    expect(words.headline).toBe('Upgrade release "web" in namespace "shop" on cluster "prod-cluster"');
    expect(words.details).toEqual(
      expect.arrayContaining([
        "Chart: oci://registry.example.com/charts/web version 1.4.2",
        "Run location: fargate, region eu-west-1",
        "Image: registry.example.com/helm@sha256:0123456789abcdef",
        "Helm 3.16.2, helm-diff 3.9.11",
        "Timeouts: inspect 15 minutes, Helm 10 minutes",
        "Approval timeout: 24 hours",
      ]),
    );
  });

  it("names the keys of the --set values and never their values", () => {
    const words = describeStep(helmStep("helm-upgrade", { set: { "image.tag": "v1-secret-build" } }));
    expect(words.details).toContain("Sets: image.tag");
    expect(JSON.stringify(words)).not.toContain("v1-secret-build");
  });

  it("names the folder, its commit and the values files of a local chart", () => {
    const words = describeStep(
      helmStep("helm-diff", {
        chart: "chart",
        chart_kind: "local",
        version: undefined,
        from: "app",
        from_repo: "shop/app",
        commit: "0123456789abcdef0123",
        values: ["values/prod.yaml"],
      }),
    );
    expect(words.details).toEqual(
      expect.arrayContaining(["Folder: app from shop/app at 0123456789ab", "Values: values/prod.yaml", "Chart: chart in the folder app"]),
    );
  });

  it("names the private repository the chart is pulled with", () => {
    const words = describeStep(helmStep("helm-upgrade", { repo: "https://charts.example.com", chart: "web", chart_kind: "repo", repository: "charts-internal" }));
    expect(words.details).toEqual(expect.arrayContaining(["Chart: web version 1.4.2", "Private repository: charts-internal"]));
  });

  it("says helm-diff fails on any change when it expects none", () => {
    expect(describeStep(helmStep("helm-diff", { expect: "no-changes" })).details).toContain("The step fails if there are any changes.");
  });

  it("words helm-rollback to the revision it names, or to the previous one", () => {
    expect(describeStep(helmStep("helm-rollback", { revision: 5 })).details).toContain("Rolls back to revision 5");
    expect(describeStep(helmStep("helm-rollback")).details).toContain("Rolls back to the previous revision");
  });

  it("words helm-uninstall and says a release that is not installed succeeds with nothing asked", () => {
    const words = describeStep(helmStep("helm-uninstall", { chart: undefined, version: undefined, chart_kind: undefined }));
    expect(words.headline).toBe('Uninstall release "web" in namespace "shop" on cluster "prod-cluster"');
    expect(words.details).toContain("A release that is not installed succeeds with nothing asked.");
  });

  it("words a step without pinned settings the way the other steps do", () => {
    const words = describeStep({ name: "release", use: "helm-upgrade" } as PlanStep);
    expect(words.headline).toBe("The plan pinned no settings for this step");
    expect(words.details).toEqual([]);
  });
});

describe("describeStep for the k8s steps", () => {
  const pinned: PlannedK8s = {
    use: "k8s-restart",
    run_in: "fargate",
    region: "eu-west-1",
    cluster: "prod",
    namespace: "shop",
    image: "registry.example.com/helm@sha256:0123456789abcdef",
    kubectl_version: "1.31.2",
    cpu: 512,
    memory: 1024,
    inspect_timeout: 900e9,
    timeout: 600e9,
    approval_timeout: 86400e9,
  };
  const k8sStep = (use: string, k8s: Partial<PlannedK8s> = {}) =>
    ({ name: "change", use, k8s: { ...pinned, use, ...k8s } }) as PlanStep;

  it.each([
    ["k8s-restart", { workload: "deployment/api" }, "Restart deployment/api in shop on prod"],
    ["k8s-scale", { workload: "deployment/api", replicas: 3 }, "Scale deployment/api to 3 replicas in shop on prod"],
    ["k8s-scale", { workload: "deployment/api", replicas: 0 }, "Scale deployment/api to 0 replicas in shop on prod"],
    ["k8s-scale", { workload: "hpa/api", min: 2, max: 5 }, "Set hpa/api to min 2, max 5 in shop on prod"],
    ["k8s-scale", { workload: "hpa/api", max: 8 }, "Set hpa/api to max 8 in shop on prod"],
    ["k8s-wait", { workloads: ["deployment/api", "statefulset/db"] }, "Wait for deployment/api, statefulset/db in shop on prod"],
    ["k8s-wait", { workloads: ["job/migrate"], condition: "Complete" }, "Wait for job/migrate to be Complete in shop on prod"],
    ["k8s-shutdown", {}, "Shut down the whole of shop on prod"],
    ["k8s-shutdown", { selector: "tier=web" }, "Shut down what matches tier=web in shop on prod"],
    ["k8s-resume", {}, "Resume the whole of shop on prod"],
    ["k8s-resume", { selector: "tier=web" }, "Resume what matches tier=web in shop on prod"],
    ["k8s-cronjob", { cronjob: "nightly", do: "suspend" }, "Suspend cronjob/nightly in shop on prod"],
    ["k8s-cronjob", { cronjob: "nightly", do: "resume" }, "Resume cronjob/nightly in shop on prod"],
    ["k8s-cronjob", { cronjob: "nightly", do: "trigger" }, "Trigger cronjob/nightly in shop on prod"],
    ["k8s-cronjob", { cronjob: "nightly", do: "trigger", wait: true }, "Trigger cronjob/nightly in shop on prod and wait for its Job"],
    ["k8s-job", { from: "app", manifest: "deploy/migrate.yaml" }, "Run the Job in app/deploy/migrate.yaml in shop on prod"],
    ["k8s-job", { from_cronjob: "nightly" }, "Run a Job from cronjob/nightly in shop on prod"],
    ["k8s-apply", { from: "app", manifests: "deploy", allow_prune: true }, "Apply manifests from app/deploy to shop on prod (prune on)"],
    ["k8s-apply", { from: "app", manifests: ".", allow_prune: false }, "Apply manifests from app to shop on prod (prune off)"],
  ] as [string, Partial<PlannedK8s>, string][])("words %s as its headline: %s", (use, fields, headline) => {
    expect(describeStep(k8sStep(use, fields)).headline).toBe(headline);
  });

  it("gives the run location, image, kubectl version and timeouts as details", () => {
    const words = describeStep(k8sStep("k8s-scale", { workload: "deployment/api", replicas: 3 }));
    expect(words.details).toEqual(
      expect.arrayContaining([
        "Run location: fargate, region eu-west-1",
        "Image: registry.example.com/helm@sha256:0123456789abcdef",
        "kubectl 1.31.2",
        "Timeouts: inspect 15 minutes, wait 10 minutes",
        "Approval timeout: 24 hours",
      ]),
    );
  });

  it("names the folder, its repository and commit, and kustomize", () => {
    const words = describeStep(k8sStep("k8s-apply", { from: "app", from_repo: "shop/app", commit: "0123456789abcdef0123", manifests: "deploy", kustomize: true }));
    expect(words.details).toEqual(expect.arrayContaining(["Folder: app from shop/app at 0123456789ab", "Rendered with kustomize"]));
  });

  it("says k8s-apply fails on any change when it expects none, and that a prune only deletes what it applied", () => {
    const words = describeStep(k8sStep("k8s-apply", { from: "app", manifests: ".", expect: "no-changes", allow_prune: true, apply_set: "shop-app" }));
    expect(words.details).toEqual(
      expect.arrayContaining(["The step fails if there are any changes.", "Prune deletes only objects this step applied (apply set shop-app)."]),
    );
  });

  it("says a step that changes nothing ends with nothing asked", () => {
    expect(describeStep(k8sStep("k8s-shutdown")).details).toContain("A namespace with nothing to change succeeds with nothing asked.");
    expect(describeStep(k8sStep("k8s-restart", { workload: "deployment/api" })).details).not.toContain(
      "A namespace with nothing to change succeeds with nothing asked.",
    );
  });

  it("shows the inspect timeout and the nothing-to-change line only for the four steps with an inspect task", () => {
    const nothing = "When there is nothing to change the step succeeds with nothing asked.";
    for (const use of ["k8s-scale", "k8s-apply"]) {
      const details = describeStep(k8sStep(use, { workload: "deployment/api" })).details;
      expect(details).toContain("Timeouts: inspect 15 minutes, wait 10 minutes");
      expect(details).toContain(nothing);
    }
    for (const use of ["k8s-restart", "k8s-wait", "k8s-job", "k8s-cronjob"]) {
      const details = describeStep(k8sStep(use, { workload: "deployment/api" })).details;
      expect(details).toContain("Timeout: wait 10 minutes");
      expect(details.some((line) => line.startsWith("Timeouts: inspect"))).toBe(false);
      expect(details).not.toContain(nothing);
    }
  });

  it("says manifests, diffs and Secret data are never shown", () => {
    expect(describeStep(k8sStep("k8s-restart", { workload: "deployment/api" })).details).toContain(
      "Manifests, diffs, and Secret and ConfigMap data are never shown.",
    );
  });

  it("words a step without pinned settings the way the other steps do", () => {
    const words = describeStep({ name: "change", use: "k8s-restart" } as PlanStep);
    expect(words.headline).toBe("The plan pinned no settings for this step");
    expect(words.details).toEqual([]);
  });
});

describe("describeStep for the eks steps", () => {
  const current = { status: "ACTIVE", version: "1.29", release_version: "1.29.8-20240917", min: 1, max: 5, desired: 3 };
  const location = { run_in: "prod-eu", region: "eu-west-1", cluster: "prod-1", cluster_version: "1.30" };
  const nodegroupStep = (eks: Partial<PlannedEKS>) =>
    ({ name: "upgrade", use: "eks-nodegroup", eks: { ...location, nodegroup: "workers", current, ...eks } }) as PlanStep;
  const addonStep = (eks: Partial<PlannedEKS>) =>
    ({ name: "cni", use: "eks-addon", eks: { ...location, addon: "vpc-cni", version: "v1.18.3-eksbuild.1", current_version: "v1.17.1-eksbuild.1", ...eks } }) as PlanStep;
  const runLocation = "Run location prod-eu (eu-west-1); cluster on Kubernetes 1.30.";

  it("words an update-version to a Kubernetes version and a release, with the current versions and the run location", () => {
    const words = describeStep(nodegroupStep({ do: "update-version", kubernetes_version: "1.30", release_version: "1.30.4-20241109" }));
    expect(words.headline).toBe("Update node group workers of cluster prod-1 to Kubernetes 1.30, release 1.30.4-20241109");
    expect(words.details).toEqual(["Now Kubernetes 1.29, release 1.29.8-20240917.", runLocation, "Not covered by Restore."]);
  });

  it("words an update-version to a release only", () => {
    const words = describeStep(nodegroupStep({ do: "update-version", release_version: "1.30.4-20241109" }));
    expect(words.headline).toBe("Update node group workers of cluster prod-1 to release 1.30.4-20241109");
  });

  it("says an update-version whose targets are in place changes nothing", () => {
    const words = describeStep(nodegroupStep({ do: "update-version", kubernetes_version: "1.30", in_place: true }));
    expect(words.details).toContain("Already in place: nothing will change.");
  });

  it("words a scale with only the sizes it gives, the current sizes and the run location", () => {
    const words = describeStep(nodegroupStep({ do: "scale", min: 2 }));
    expect(words.headline).toBe("Scale node group workers of cluster prod-1 to min 2");
    expect(words.details).toEqual(["Now min 1, max 5, desired 3.", runLocation, "Not covered by Restore."]);
  });

  it("words a scale with all three sizes", () => {
    const words = describeStep(nodegroupStep({ do: "scale", min: 2, max: 10, desired: 4 }));
    expect(words.headline).toBe("Scale node group workers of cluster prod-1 to min 2, max 10, desired 4");
  });

  it("words an eks-addon update with its version, the current one, the conflicts rule and the run location", () => {
    const words = describeStep(addonStep({ resolve_conflicts: "none" }));
    expect(words.headline).toBe("Update add-on vpc-cni of cluster prod-1 to v1.18.3-eksbuild.1");
    expect(words.details).toEqual([
      "Now v1.17.1-eksbuild.1.",
      "Conflicts: none (the update fails on a conflict).",
      runLocation,
      "Not covered by Restore.",
    ]);
  });

  it.each([
    ["preserve", "Conflicts: preserve (keeps changed values)."],
    ["overwrite", "Conflicts: overwrite (replaces changed values)."],
  ])("words resolve_conflicts %s", (resolveConflicts, line) => {
    expect(describeStep(addonStep({ resolve_conflicts: resolveConflicts })).details).toContain(line);
  });

  it("says an eks-addon whose version is in place changes nothing", () => {
    const words = describeStep(addonStep({ resolve_conflicts: "none", in_place: true }));
    expect(words.details).toContain("Already in place: nothing will change.");
  });

  it("gives the approval timeout of an eks step that asks for approval", () => {
    const words = describeStep(nodegroupStep({ do: "update-version", kubernetes_version: "1.30", approval_timeout: 86400e9 }));
    expect(words.details).toContain("Approval timeout: 24 hours");
  });
});

describe("describeStep, scan sources and snyk-check", () => {
  const step = (over: Partial<PlanStep>): PlanStep => ({ name: "s", use: "ecr-promote", ...over });
  const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";
  const ecrOnlyScan: NonNullable<PlanStep["scan"]> = {
    gate: { fail_on: "critical", allow_unscanned: false },
    status: "complete",
    verdict: "pass",
    reason: "no finding reaches the gate",
    counts: { medium: 4 },
  };
  const bothScan: NonNullable<PlanStep["scan"]> = {
    gate: { fail_on: "critical", allow_unscanned: false, sources: ["ecr", "snyk"] },
    status: "pending",
    verdict: "wait",
    reason: "Snyk has not scanned it yet",
    counts: { medium: 4 },
    sources: [
      { source: "ecr", status: "complete", reason: "no finding reaches the gate", counts: { medium: 4 } },
      { source: "snyk", status: "pending", reason: "not in Snyk yet" },
    ],
    findings: [
      { cve: "CVE-2024-1", severity: "medium", package: "zlib", source: "ecr" },
      { cve: "SNYK-2024-2", severity: "medium", package: "openssl", version: "3.0.1", fixed_version: "3.0.2", source: "snyk" },
    ],
  };

  it("leaves an ECR-only gate exactly as it was, with or without sources in the plan", () => {
    const base = { digest, bytes: 1024, outcome: "copy", from: "a", to: "b" };
    const without = describeStep(step({ ...base, scan: ecrOnlyScan }));
    const withDefault = describeStep(
      step({
        ...base,
        scan: {
          ...ecrOnlyScan,
          gate: { ...ecrOnlyScan.gate, sources: ["ecr"] },
          sources: [{ source: "ecr", status: "complete", reason: "no finding reaches the gate", counts: { medium: 4 } }],
        },
      }),
    );
    expect(without.details).toEqual([
      "Scan gate: fails on critical or worse; an unscanned image fails",
      "Scan: no finding reaches the gate (4 medium)",
      "The images already in the repository are never removed, and the version tag is never overwritten.",
      "Not covered by Restore.",
    ]);
    expect(withDefault.details).toEqual(without.details);
  });

  it("names the sources and says what each one saw when the gate reads more than ECR", () => {
    const words = describeStep(step({ digest, bytes: 1024, outcome: "copy", scan: bothScan }));
    expect(words.details.slice(0, 5)).toEqual([
      "Scan gate: fails on critical or worse; an unscanned image fails",
      "Sources: ECR, Snyk",
      "Not scanned yet: the leg waits for the scan.",
      "ECR: complete, no finding reaches the gate (4 medium)",
      "Snyk: pending, not in Snyk yet",
    ]);
  });

  it("names the check without an image when the plan has no snyk_check", () => {
    const words = describeStep(step({ use: "snyk-check" }));
    expect(words.headline).toBe("Check an image in Snyk");
  });

  it("tags each finding with its source when there is more than one, and not otherwise", () => {
    const both = describeStep(step({ digest, bytes: 1024, outcome: "copy", scan: bothScan }));
    expect(both.table?.rows).toEqual([
      ["CVE-2024-1 [ecr]", "medium", "zlib", "no fix known"],
      ["SNYK-2024-2 [snyk]", "medium", "openssl 3.0.1", "3.0.2"],
    ]);
    const single = describeStep(
      step({
        digest,
        bytes: 1024,
        outcome: "copy",
        scan: { ...ecrOnlyScan, gate: { ...ecrOnlyScan.gate, sources: ["snyk"] }, sources: [{ source: "snyk", status: "complete" }], findings: [{ cve: "SNYK-1", severity: "high", source: "snyk" }] },
      }),
    );
    expect(single.table?.rows).toEqual([["SNYK-1", "high", "", "no fix known"]]);
  });

  it("words a snyk-check step by its repository and tag, with the scan details and what it changes", () => {
    const words = describeStep(
      step({
        use: "snyk-check",
        digest,
        snyk_check: { account: "111122223333", region: "eu-west-1", repository: "api", reference: "1.4.2" },
        scan: { ...bothScan, gate: { ...bothScan.gate, sources: ["snyk"] }, sources: undefined, findings: undefined },
      }),
    );
    expect(words.headline).toBe("Check api:1.4.2 in Snyk");
    expect(words.details).toContain("Image sha256:0123456789ab in 111122223333 (eu-west-1)");
    expect(words.details).toContain("Sources: Snyk");
    expect(words.details).toContain("Changes nothing: the image is only read, and nothing is copied or locked.");
  });

  it("shortens a digest reference in the snyk-check title", () => {
    const words = describeStep(
      step({ use: "snyk-check", snyk_check: { account: "1", region: "r", repository: "api", reference: digest } }),
    );
    expect(words.headline).toBe("Check api@sha256:0123456789ab in Snyk");
  });

  it("says the snyk-check scan was not read when the plan has no scan status", () => {
    const words = describeStep(
      step({ use: "snyk-check", snyk_check: { account: "1", region: "r", repository: "api", reference: "1" }, scan: { gate: { fail_on: "high", allow_unscanned: false, sources: ["snyk"] } } }),
    );
    expect(words.details).toContain("Scan findings were not read (see the plan's checks).");
  });
});
