// Small questions about a plan that more than one screen asks.
import type {
  Check,
  ConfigItem,
  Plan,
  PlanDatabase,
  PlanLambda,
  PlanLogGroup,
  PlanService,
  PlanStep,
  PlannedK8s,
  PlannedRecord,
  RunLeg,
  RunStep,
} from "../../api/types";
import { formatDuration } from "../jobs/jobFormat";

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

/** A wait in seconds as the plan words it: "2m", "90s", "1m 30s". */
function waitText(seconds: number): string {
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (minutes === 0) return `${rest}s`;
  if (rest === 0) return `${minutes}m`;
  return `${minutes}m ${rest}s`;
}

/**
 * The plan's sentence for a batched step: its waves in order (services in leg order), the wait after each,
 * and what a wave that does not fully succeed does to the rest. Empty for a step with one batch or none.
 */
export function batchPlanText(step: RunStep, legs: RunLeg[]): string {
  const count = step.batches ?? 0;
  if (count <= 1) return "";
  const waves = Array.from({ length: count }, (_, index) =>
    legs
      .filter((leg) => leg.step_id === step.id && leg.batch === index + 1)
      .sort((a, b) => a.id - b.id)
      .map((leg) => leg.service)
      .join(", "),
  );
  const wait = step.batch_wait
    ? `, waiting ${waitText(step.batch_wait)} after each`
    : "";
  return `Runs in ${count} batches of ${step.batch_size ?? 0}${wait}: ${waves.join(" · ")}. If a batch does not fully succeed, the ones after it are not started.`;
}

/** A size in bytes in the unit a person reads at a glance: "9 B", "18.3 MB". */
export function formatBytes(bytes: number): string {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  const text = unit === 0 ? String(value) : value.toFixed(1);
  return `${text} ${units[unit]}`;
}

function objects(count: number) {
  return `${count} ${count === 1 ? "object" : "objects"}`;
}

/** The words for one resolved step: a headline, an emphasised part (what a delete removes), and further lines. */
export interface StepDescription {
  name: string;
  use: string;
  headline: string;
  /** Said with the weight of a warning, after the headline. */
  emphasis?: string;
  /** A small table shown after the headline: rows of text, one per item, under the given columns. */
  table?: { columns: string[]; rows: string[][] };
  details: string[];
  /** Set when the plan could not read what the step works on. */
  unreadable?: string;
}

const withAccount = (account: string | undefined, verb: string) =>
  account ? ` (${verb} with account ${account})` : "";

/** The rows an approver reads for a terragrunt-plan or terragrunt-apply step; the apply adds its timeout, destroy rule and outputs. */
function terragruntWords(step: PlanStep, applies: boolean): Pick<StepDescription, "headline" | "details"> {
  const pinned = step.terragrunt;
  if (!pinned) return { headline: "The plan pinned no settings for this step", details: [] };
  const scope = pinned?.all ? `every unit under "${pinned.path}"` : `unit "${pinned?.path ?? ""}"`;
  const details: string[] = [];
  if (pinned?.repo) {
    details.push(`Repository: ${pinned.repo}${pinned.commit ? ` at ${pinned.commit.slice(0, 12)}` : ""}`);
  }
  details.push(`Folder: ${pinned?.from ?? ""}`);
  details.push(`Units: ${pinned?.path ?? ""}${pinned?.all ? " (every unit under it)" : ""}`);
  details.push(`Run location: ${pinned?.run_in ?? ""}${pinned?.region ? `, region ${pinned.region}` : ""}`);
  details.push(`Image: ${pinned?.image ?? ""}`);
  if (pinned && (pinned.cpu || pinned.memory)) {
    details.push(`Size: ${[pinned.cpu ? `cpu ${pinned.cpu}` : "", pinned.memory ? `memory ${pinned.memory}` : ""].filter(Boolean).join(", ")}`);
  }
  if (pinned?.all) details.push(`Parallelism: ${pinned.parallelism} at a time`);
  const timeouts = [`plan ${formatDuration(pinned?.plan_timeout ?? 0)}`];
  if (applies) timeouts.push(`apply ${formatDuration(pinned?.apply_timeout ?? 0)}`);
  details.push(`Timeouts: ${timeouts.join(", ")}`);
  if (applies) details.push(`Approval timeout: ${formatDuration(pinned?.approval_timeout ?? 0)}`);
  if (applies) details.push(`Destroy: ${pinned?.allow_destroy ? "allowed" : "refused"}`);
  if (pinned?.expect === "no-changes") details.push("Expect: no changes");
  if (pinned?.outputs && pinned.outputs.length > 0) details.push(`Outputs: ${pinned.outputs.join(", ")}`);
  details.push(`Plan files: ${pinned?.retention === "run" ? "deleted at the end of the run" : "deleted at the end of the step"}`);
  return {
    headline: applies ? `Apply ${scope} in "${pinned?.from ?? ""}"` : `Plan ${scope} in "${pinned?.from ?? ""}"`,
    details,
  };
}

function s3ActionWords(step: PlanStep): Pick<StepDescription, "headline" | "emphasis" | "details"> {
  const details: string[] = [];
  const source = step.source;
  if (step.do === "get") {
    if (source) {
      const first = source.objects?.[0];
      details.push(
        source.prefix
          ? `${objects(source.count)}, ${formatBytes(source.total_size)} under ${step.from ?? ""}`
          : first
            ? `${objects(source.count)}, ${formatBytes(source.total_size)}, ETag "${first.etag}"`
            : `${objects(source.count)}, ${formatBytes(source.total_size)}`,
      );
    }
    return {
      headline: `Copy ${step.from ?? ""}${withAccount(step.from_account, "read")} into the workspace${step.to ? ` as "${step.to}"` : ""}`,
      details,
    };
  }
  if (step.do === "put") {
    return {
      headline: `Copy workspace "${step.from ?? ""}" to ${step.to ?? ""}${withAccount(step.to_account, "written")}`,
      details,
    };
  }
  if (step.do === "delete") {
    const limit = step.max_objects ? ` (at most ${step.max_objects})` : "";
    return {
      headline: `Delete ${step.target ?? ""}${step.account ? ` with account ${step.account}` : ""}`,
      emphasis: step.matched
        ? `${objects(step.matched.count)}, ${formatBytes(step.matched.total_size)}${limit}`
        : undefined,
      details,
    };
  }
  return { headline: `S3 action ${step.do ?? ""}`.trim(), details };
}

const NOT_RESTORED = "Not covered by Restore.";

const noun = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`;

function sizes(min: number | undefined, max: number | undefined, desired: number | undefined) {
  return [
    min === undefined ? "" : `min ${min}`,
    max === undefined ? "" : `max ${max}`,
    desired === undefined ? "" : `desired ${desired}`,
  ]
    .filter(Boolean)
    .join(", ");
}

function ec2Words(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const instances = step.instances ?? [];
  const verb = { stop: "Stop", start: "Start", reboot: "Reboot" }[step.do ?? ""] ?? "Act on";
  return {
    headline: `${verb} ${noun(instances.length, "EC2 instance", "EC2 instances")}`,
    details: [
      ...instances.map((instance) => `${instance.name ? `${instance.id} ${instance.name}` : instance.id}, ${instance.state}`),
      NOT_RESTORED,
    ],
  };
}

/** What a rds-action step does to one database, judged by the state the plan read. */
function rdsWhat(step: PlanStep, database: PlanDatabase): string {
  const state = database.state;
  switch (step.do) {
    case "stop":
      if (state === "available") return "will be stopped";
      if (state === "stopped") return "already stopped; left alone";
      if (state === "stopping") return "already stopping; left alone";
      return "will be stopped once it is available";
    case "start":
      if (state === "stopped") return "will be started";
      if (state === "stopping") return "will be started once it is stopped";
      return "already running; left alone";
    case "reboot":
      return "will be rebooted";
    case "snapshot":
      return `snapshot ${database.snapshot ?? ""}`;
    default:
      return "";
  }
}

function rdsWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const databases = step.databases ?? [];
  const leftOut = step.left_out ?? [];
  const verb = { stop: "Stop", start: "Start", reboot: "Reboot", snapshot: "Take a snapshot of" }[step.do ?? ""] ?? "Act on";
  const details = databases.flatMap((database) => {
    const label = `${database.id} (${database.kind}${database.engine ? `, ${database.engine}` : ""})`;
    const line = `${label}, ${database.state}: ${rdsWhat(step, database)}`;
    const snapshots = database.snapshots ?? 0;
    return step.do === "snapshot" && snapshots > 0
      ? [line, `${noun(snapshots, "snapshot", "snapshots")} taken by Yumdrake ${snapshots === 1 ? "exists" : "exist"} for ${database.id}`]
      : [line];
  });
  details.push(...leftOut.map((member) => `${member.id} is part of cluster ${member.cluster}; handled through the cluster`));
  if (step.do === "stop") {
    details.push("RDS starts a stopped database again by itself after 7 days; run this job at least weekly to keep it stopped.");
  }
  const covered = step.do === "stop" || step.do === "start";
  details.push(covered ? "Not covered by Restore; a job with do: start starts the databases again." : NOT_RESTORED);
  return {
    headline: `${verb} ${noun(databases.length, "RDS database", "RDS databases")}`,
    details,
  };
}

const SSM_DEFAULT_TIMEOUT = 10 * 60e9;
/** Added to each wave's timeout for the send and the wait for the results, as the executor does. */
const SSM_WAVE_SLACK = 60e9;

/** Plain words for an ssm-command: where it runs, the command as written, its env and how the instances are paced. */
function ssmCommandWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const instances = step.instances ?? [];
  const concurrency = step.max_concurrency ?? 1;
  const timeout = step.command_timeout ?? SSM_DEFAULT_TIMEOUT;
  const waves = Math.ceil(instances.length / concurrency);
  const longest = waves * (timeout + SSM_WAVE_SLACK);
  const instanceLines = instances.map((instance) => {
    const managed = instance.platform
      ? [instance.platform, instance.ping_status].filter(Boolean)
      : ["not managed by Systems Manager"];
    const label = instance.name ? `${instance.id} ${instance.name}` : instance.id;
    return `${label}, ${[instance.state, ...managed].join(", ")}`;
  });
  const commandLines = (step.shell ?? "").split("\n");
  const envLines = Object.entries(step.env ?? {}).map(
    ([name, value]) => `${name}=${step.fill_in?.includes(`env ${name}`) ? shownOutputs(value) : value}`,
  );
  return {
    headline: `Run a command on ${noun(instances.length, "EC2 instance", "EC2 instances")}`,
    details: [
      ...instanceLines,
      ...commandLines,
      ...envLines,
      `${concurrency} at a time`,
      `timeout ${formatDuration(timeout)}`,
      `Longest time: ${formatDuration(longest)}`,
      "Runs as root on each instance. Not restorable.",
    ],
  };
}

function asgWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const groups = step.groups ?? [];
  const lines = groups.map((group) => {
    const now = sizes(group.min, group.max, group.desired);
    switch (step.do) {
      case "stop":
        return `Stop Auto Scaling group ${group.name} (now ${now})`;
      case "start":
        if (group.recorded)
          return `Start ${group.name} at the recorded sizes (${sizes(group.recorded.min, group.recorded.max, group.recorded.desired)})`;
        if (group.desired > 0)
          return `Leave ${group.name} alone: nothing was recorded and it already wants ${noun(group.desired, "instance", "instances")}`;
        return step.count
          ? `Start ${group.name} with ${noun(step.count, "instance", "instances")} (nothing was recorded; now ${now})`
          : `Start ${group.name} (nothing was recorded; now ${now})`;
      case "set":
        return `Set ${group.name} to ${sizes(step.set?.min, step.set?.max, step.set?.desired)} (now ${now})`;
      case "refresh":
        return `Refresh the instances of ${group.name}`;
      default:
        return `Act on Auto Scaling group ${group.name}`;
    }
  });
  return { headline: lines[0] ?? "Act on Auto Scaling groups", details: [...lines.slice(1), NOT_RESTORED] };
}

/** The functions a Lambda step acts on: its lambdas, or its one lambda (undefined when the plan has neither). */
function lambdaTargets(step: PlanStep): (PlanLambda | undefined)[] {
  return step.lambdas && step.lambdas.length > 0 ? step.lambdas : [step.lambda];
}

/** "version 40 at 10%, version 39 at 25%" for an alias's additional version weights. */
function splitText(weights: Record<string, number>): string {
  return Object.entries(weights)
    .map(([version, weight]) => `version ${version} at ${Math.round(weight * 100)}%`)
    .join(", ");
}

/** Plain words for a lambda-deploy: where the package comes from and what Restore can do. */
function lambdaDeployWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const fns = lambdaTargets(step);
  const first = fns[0];
  const several = fns.length > 1;
  const names = fns.map((fn) => fn?.function ?? "").join(", ");
  const region = first?.region ?? "";
  const target = several ? `functions ${names} in ${region}` : `function ${first?.function ?? ""} in ${region}`;
  const details: string[] = [];
  let headline: string;
  if (!step.from) {
    headline = several ? `Deploy container images to ${target}` : `Deploy container image ${first?.image ?? ""} to ${target}`;
  } else if (step.from.startsWith("s3://")) {
    headline = `Deploy ${step.from} to ${target}`;
    const object = step.source?.objects?.[0];
    if (object) details.push(`Source pinned to ${object.version_id ? `version ${object.version_id}` : `ETag ${object.etag}`}.`);
  } else {
    headline = `Deploy workspace "${step.from}" to ${target}`;
    details.push("The folder is zipped when the step runs; a package sent directly may be at most 50 MB.");
  }
  for (const fn of fns) {
    const name = fn?.function ?? "";
    if (several && !step.from) details.push(`${name}: image ${fn?.image ?? ""}.`);
    if (fn?.code_sha256)
      details.push(several ? `${name} holds code hash ${fn.code_sha256} now.` : `The function holds code hash ${fn.code_sha256} now.`);
    if (!fn?.alias) {
      details.push(
        several
          ? `${name}: no alias: a version is published but no alias is moved, and the step cannot be restored.`
          : "No alias: a version is published but no alias is moved, and the step cannot be restored.",
      );
    } else if (several) {
      details.push(`${name}: publishes a version and moves alias ${fn.alias} from ${fn.alias_version ?? ""} to it. Restore points it back.`);
    } else {
      details.push(`A version is published and alias ${fn.alias} is moved from version ${fn.alias_version ?? ""} to it. Restore points the alias back.`);
    }
  }
  return { headline, details };
}

/** Plain words for a lambda-alias: the version each alias is pointed at, what it was on and any split it resets. */
function lambdaAliasWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const lines = lambdaTargets(step).flatMap((fn) => {
    const name = fn?.function ?? "";
    const alias = fn?.alias ?? "";
    const target = fn?.target_version ?? "";
    if (fn?.in_place) return [`Alias ${alias} of ${name} already points at version ${target}; nothing to change`];
    const now = fn?.alias_version ? ` (now ${fn.alias_version})` : "";
    const words = [`Points alias ${alias} of ${name} at version ${target}${now}`];
    if (fn?.alias_weights)
      words.push(
        `The split (${splitText(fn.alias_weights)}) is reset, and all traffic goes to version ${target}. Restore puts the split back.`,
      );
    return words;
  });
  return { headline: lines[0] ?? "Point an alias at a version", details: lines.slice(1) };
}

/** Plain words for a lambda-shift: the version each alias moves from and to, and that it is done in steps. */
function lambdaShiftWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const lines = lambdaTargets(step).map((fn) => {
    const name = fn?.function ?? "";
    const alias = fn?.alias ?? "";
    if (fn?.in_place) return `Alias ${alias} of ${name} already points at version ${fn.target_version ?? ""}; nothing to change`;
    const to = fn?.target_version ? `version ${fn.target_version}` : `the version of step ${fn?.target_step ?? ""}`;
    return `Shifts alias ${alias} of ${name} from version ${fn?.alias_version ?? ""} to ${to}`;
  });
  return { headline: lines[0] ?? "Shift an alias to a version", details: lines.slice(1) };
}

/** Plain words for a lambda-check: which function or alias is read; nothing is changed. */
function lambdaCheckWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const lines = lambdaTargets(step).map((fn) => `Checks ${fn?.function ?? ""}${fn?.qualifier ? `:${fn.qualifier}` : ""} in ${fn?.region ?? ""}`);
  return {
    headline: lines[0] ?? "Check the metrics of a function",
    details: [...lines.slice(1), "Reads the metrics and alarms only; nothing is changed."],
  };
}

/** Plain words for a restore-lambda: which alias goes back to which version, and the split it puts back. */
function restoreLambdaWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  if (step.restore_lambdas && step.restore_lambdas.length > 1) {
    const restores = step.restore_lambdas;
    return {
      headline: `Point the aliases of functions ${restores.map((restore) => restore.function).join(", ")} back`,
      details: [
        ...restores.map(
          (restore) =>
            `${restore.function}: alias ${restore.alias} back at version ${restore.back_to}; run #${restore.source_run} moved it to version ${restore.set_version}.${restore.back_to_weights ? ` Puts the split back too: ${splitText(restore.back_to_weights)}.` : ""}`,
        ),
        "If somebody moved an alias since, it is left as it is.",
      ],
    };
  }
  const restore = step.restore_lambdas?.[0] ?? step.restore_lambda;
  const details = [`Run #${restore?.source_run ?? ""} moved it to version ${restore?.set_version ?? ""}.`];
  if (restore?.back_to_weights) details.push(`Puts the split back too: ${splitText(restore.back_to_weights)}.`);
  details.push("If somebody moved the alias since, it is left as it is.");
  return {
    headline: `Point alias ${restore?.alias ?? ""} of ${restore?.function ?? ""} back at version ${restore?.back_to ?? ""}`,
    details,
  };
}

/** Plain words for a lambda-invoke: what is sent, what must come back and that it is never repeated. */
function lambdaInvokeWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const fn = step.lambda;
  const target = `${fn?.function ?? ""}${step.qualifier ? `:${step.qualifier}` : ""}`;
  const details = [`Payload: ${step.payload || "{}"}`];
  if (step.expect_text) details.push(`The answer must contain "${step.expect_text}".`);
  details.push("A function error fails the step. The call is never repeated, and Restore does not cover it.");
  return { headline: `Call function ${target} in ${fn?.region ?? ""}`, details };
}

/** Plain words for an http-request: exactly what is sent (no secret value), what must come back and that it is sent once. */
function httpRequestWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const byName = ([a]: [string, string], [b]: [string, string]) => (a < b ? -1 : a > b ? 1 : 0);
  const details = Object.entries(step.headers ?? {})
    .sort(byName)
    .map(([name, value]) => `${name}: ${value}`);
  for (const secret of [...(step.secrets ?? [])].sort((x, y) => (x.env < y.env ? -1 : x.env > y.env ? 1 : 0)))
    details.push(`${secret.env} ← secret ${secret.name}`);
  details.push(step.body ? `Body: ${step.body}` : "No body is sent.");
  details.push(
    `Expected: status ${step.expect_status ?? 200}${step.expect_text ? ` and the answer contains ${JSON.stringify(step.expect_text)}` : ""}.`,
  );
  details.push("Sent once; an unanswered request is never repeated.");
  details.push("It cannot be restored: to undo it, write the opposite request in on_failure.");
  return { headline: `${step.method ?? ""} ${step.url ?? ""}`, details };
}

/** Plain words for a github-workflow: what is started where, with which inputs, and that a start is never repeated. */
function githubWorkflowWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const inputs = Object.entries(step.inputs ?? {}).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  return {
    headline: `Start workflow ${step.workflow ?? ""} of ${step.repo ?? ""} at ${step.ref ?? ""} and wait for its run`,
    details: [
      inputs.length > 0 ? `Inputs: ${inputs.map(([name, value]) => `${name}=${value}`).join(", ")}` : "No inputs.",
      "Only a run that ends in success passes. A start that got no answer is never sent again, and Restore does not cover it.",
    ],
  };
}

/** Plain words for a terraducktel-plan, -apply or -drift: the workspace, what the plan saw of it and the rules the step enforces. */
function terraDuckTelWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const tdt = step.terraducktel;
  const workspace = `${tdt?.workspace_name ?? ""} (${tdt?.workspace_id ?? ""})`;
  const headline = {
    "terraducktel-plan": `Plan Terraform in workspace ${workspace}`,
    "terraducktel-apply": `Apply Terraform in workspace ${workspace}`,
    "terraducktel-drift": `Check workspace ${workspace} for drift`,
  }[step.use] ?? `Use workspace ${workspace}`;
  const details = [`Connection: ${tdt?.connection ?? ""} at ${tdt?.connection_url ?? ""}`];
  if (tdt?.branch) details.push(`Branch: ${tdt.branch}`);
  if (tdt?.drift_status) details.push(`Drift status: ${tdt.drift_status}`);
  if (tdt?.lock_held)
    details.push(`Warning: the workspace's state is locked${tdt.lock_run_id ? ` (TerraDuckTel run ${tdt.lock_run_id})` : ""}.`);
  if (step.use === "terraducktel-plan" && tdt?.expect === "no-changes") details.push("The step fails if the plan has any changes.");
  if (step.use === "terraducktel-apply") {
    details.push(tdt?.allow_destroy ? "Destroying resources is allowed." : "A plan that destroys resources fails the step.");
    const approvers = [
      ...(tdt?.approver_groups?.length ? [`groups ${tdt.approver_groups.join(", ")}`] : []),
      ...(tdt?.approver_users?.length ? [`users ${tdt.approver_users.join(", ")}`] : []),
    ];
    if (approvers.length > 0)
      details.push(`Approvers: ${approvers.join("; ")}. The person who started the run never counts.`);
  }
  if (step.use === "terraducktel-drift") {
    if (tdt?.fail_on === "drifted") details.push("The step fails if the workspace has drift.");
    if (tdt?.max_age) details.push(`The latest drift report must be at most ${formatDuration(tdt.max_age)} old.`);
  }
  return { headline, details };
}

const helmVerbs: Record<string, string> = {
  "helm-diff": "Diff",
  "helm-upgrade": "Upgrade",
  "helm-rollback": "Roll back",
  "helm-uninstall": "Uninstall",
};

/** The rows an approver reads for a helm-* step. Only the names of --set keys are shown, never their values or a manifest. */
function helmWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const pinned = step.helm;
  if (!pinned) return { headline: "The plan pinned no settings for this step", details: [] };
  const release = `release "${pinned.release}" in namespace "${pinned.namespace}" on cluster "${pinned.cluster}"`;
  const details: string[] = [];
  if (pinned.chart_kind === "local") {
    details.push(`Chart: ${pinned.chart ?? ""} in the folder ${pinned.from ?? ""}`);
  } else if (pinned.chart) {
    details.push(`Chart: ${pinned.chart}${pinned.version ? ` version ${pinned.version}` : ""}`);
  }
  if (pinned.repo) details.push(`Chart repository: ${pinned.repo}`);
  if (pinned.repository) details.push(`Private repository: ${pinned.repository}`);
  if (pinned.from) {
    details.push(
      `Folder: ${pinned.from}${pinned.from_repo ? ` from ${pinned.from_repo}` : ""}${pinned.commit ? ` at ${pinned.commit.slice(0, 12)}` : ""}`,
    );
  }
  if (pinned.values && pinned.values.length > 0) details.push(`Values: ${pinned.values.join(", ")}`);
  const setKeys = Object.keys(pinned.set ?? {});
  if (setKeys.length > 0) details.push(`Sets: ${setKeys.join(", ")}`);
  if (step.use === "helm-rollback") {
    details.push(pinned.revision ? `Rolls back to revision ${pinned.revision}` : "Rolls back to the previous revision");
  }
  if (step.use === "helm-uninstall") {
    details.push("A release that is not installed succeeds with nothing asked.");
  }
  if (step.use === "helm-diff" && pinned.expect === "no-changes") {
    details.push("The step fails if there are any changes.");
  }
  details.push(`Run location: ${pinned.run_in}${pinned.region ? `, region ${pinned.region}` : ""}`);
  details.push(`Image: ${pinned.image}`);
  details.push(`Helm ${pinned.helm_version}, helm-diff ${pinned.diff_version}`);
  const timeouts = [`inspect ${formatDuration(pinned.inspect_timeout)}`];
  if (pinned.helm_timeout) timeouts.push(`Helm ${formatDuration(pinned.helm_timeout)}`);
  details.push(`Timeouts: ${timeouts.join(", ")}`);
  if (pinned.approval_timeout) details.push(`Approval timeout: ${formatDuration(pinned.approval_timeout)}`);
  details.push("Values and rendered manifests are never shown.");
  return { headline: `${helmVerbs[step.use] ?? "Use"} ${release}`, details };
}

const joinPath = (folder: string | undefined, inside: string | undefined): string =>
  [folder, inside && inside !== "." ? inside : ""].filter(Boolean).join("/");

/** The headline of a k8s-* step, from what the plan pinned. */
function k8sHeadline(pinned: PlannedK8s): string {
  const where = `in ${pinned.namespace} on ${pinned.cluster}`;
  switch (pinned.use) {
    case "k8s-job":
      return pinned.from_cronjob
        ? `Run a Job from cronjob/${pinned.from_cronjob} ${where}`
        : `Run the Job in ${joinPath(pinned.from, pinned.manifest)} ${where}`;
    case "k8s-restart":
      return `Restart ${pinned.workload ?? ""} ${where}`;
    case "k8s-scale": {
      if (pinned.replicas !== undefined) return `Scale ${pinned.workload ?? ""} to ${pinned.replicas} replicas ${where}`;
      const bounds = [pinned.min !== undefined ? `min ${pinned.min}` : "", pinned.max !== undefined ? `max ${pinned.max}` : ""].filter(Boolean);
      return `Set ${pinned.workload ?? ""} to ${bounds.join(", ")} ${where}`;
    }
    case "k8s-wait":
      return `Wait for ${(pinned.workloads ?? []).join(", ")}${pinned.condition ? ` to be ${pinned.condition}` : ""} ${where}`;
    case "k8s-shutdown":
    case "k8s-resume": {
      const verb = pinned.use === "k8s-shutdown" ? "Shut down" : "Resume";
      return pinned.selector
        ? `${verb} what matches ${pinned.selector} ${where}`
        : `${verb} the whole of ${pinned.namespace} on ${pinned.cluster}`;
    }
    case "k8s-apply":
      return `Apply manifests from ${joinPath(pinned.from, pinned.manifests)} to ${pinned.namespace} on ${pinned.cluster} (prune ${pinned.allow_prune ? "on" : "off"})`;
    case "k8s-cronjob": {
      const verbs: Record<string, string> = { suspend: "Suspend", resume: "Resume", trigger: "Trigger" };
      const verb = verbs[pinned.do ?? ""] ?? "Act on";
      return `${verb} cronjob/${pinned.cronjob ?? ""} ${where}${pinned.do === "trigger" && pinned.wait ? " and wait for its Job" : ""}`;
    }
    default:
      return `Change ${where}`;
  }
}

/** The rows an approver reads for a k8s-* step. Never a manifest, a diff or a value. */
function k8sWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const pinned = step.k8s;
  if (!pinned) return { headline: "The plan pinned no settings for this step", details: [] };
  const details: string[] = [];
  if (pinned.from) {
    details.push(
      `Folder: ${pinned.from}${pinned.from_repo ? ` from ${pinned.from_repo}` : ""}${pinned.commit ? ` at ${pinned.commit.slice(0, 12)}` : ""}`,
    );
  }
  if (pinned.kustomize) details.push("Rendered with kustomize");
  if (pinned.use === "k8s-apply" && pinned.expect === "no-changes") details.push("The step fails if there are any changes.");
  if (pinned.use === "k8s-apply" && pinned.allow_prune) {
    details.push(`Prune deletes only objects this step applied${pinned.apply_set ? ` (apply set ${pinned.apply_set})` : ""}.`);
  }
  const inspects = ["k8s-scale", "k8s-shutdown", "k8s-resume", "k8s-apply"].includes(pinned.use);
  if (pinned.use === "k8s-shutdown" || pinned.use === "k8s-resume") {
    details.push("A namespace with nothing to change succeeds with nothing asked.");
  } else if (inspects) {
    details.push("When there is nothing to change the step succeeds with nothing asked.");
  }
  details.push(`Run location: ${pinned.run_in}${pinned.region ? `, region ${pinned.region}` : ""}`);
  details.push(`Image: ${pinned.image}`);
  details.push(`kubectl ${pinned.kubectl_version}`);
  details.push(
    inspects
      ? `Timeouts: inspect ${formatDuration(pinned.inspect_timeout)}, wait ${formatDuration(pinned.timeout)}`
      : `Timeout: wait ${formatDuration(pinned.timeout)}`,
  );
  if (pinned.approval_timeout) details.push(`Approval timeout: ${formatDuration(pinned.approval_timeout)}`);
  details.push("Manifests, diffs, and Secret and ConfigMap data are never shown.");
  return { headline: k8sHeadline(pinned), details };
}

const EKS_CONFLICTS: Record<string, string> = {
  none: "none (the update fails on a conflict)",
  preserve: "preserve (keeps changed values)",
  overwrite: "overwrite (replaces changed values)",
};

/** The rows an approver reads for an eks-nodegroup or eks-addon step: the target, what the plan saw now, the run location and what Restore does not cover. */
function eksWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const pinned = step.eks;
  if (!pinned) return { headline: "The plan pinned no settings for this step", details: [] };
  const location = `Run location ${pinned.run_in} (${pinned.region})${pinned.cluster_version ? `; cluster on Kubernetes ${pinned.cluster_version}` : ""}.`;
  const tail = [
    ...(pinned.in_place ? ["Already in place: nothing will change."] : []),
    ...(pinned.approval_timeout ? [`Approval timeout: ${formatDuration(pinned.approval_timeout)}`] : []),
    NOT_RESTORED,
  ];
  if (step.use === "eks-addon") {
    const key = pinned.resolve_conflicts ?? "none";
    return {
      headline: `Update add-on ${pinned.addon ?? ""} of cluster ${pinned.cluster} to ${pinned.version ?? ""}`,
      details: [
        ...(pinned.current_version ? [`Now ${pinned.current_version}.`] : []),
        `Conflicts: ${EKS_CONFLICTS[key] ?? key}.`,
        location,
        ...tail,
      ],
    };
  }
  const current = pinned.current;
  if (pinned.do === "scale") {
    return {
      headline: `Scale node group ${pinned.nodegroup ?? ""} of cluster ${pinned.cluster} to ${sizes(pinned.min, pinned.max, pinned.desired)}`,
      details: [
        ...(current ? [`Now ${sizes(current.min, current.max, current.desired)}.`] : []),
        location,
        ...tail,
      ],
    };
  }
  const target = [
    ...(pinned.kubernetes_version ? [`Kubernetes ${pinned.kubernetes_version}`] : []),
    ...(pinned.release_version ? [`release ${pinned.release_version}`] : []),
  ];
  return {
    headline: `Update node group ${pinned.nodegroup ?? ""} of cluster ${pinned.cluster} to ${target.join(", ")}`,
    details: [
      ...(current ? [`Now Kubernetes ${current.version}, release ${current.release_version}.`] : []),
      location,
      ...tail,
    ],
  };
}

function eventsWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const rules = step.rules ?? [];
  const verb = { disable: "Disable", enable: "Enable" }[step.do ?? ""] ?? "Act on";
  const lines = rules.map((rule) => {
    let what = "left as it is";
    if (step.do === "disable" && rule.state !== "DISABLED") what = "will be disabled and tagged yumdrake:resume";
    else if (step.do === "disable" && rule.resume) what += " (Yumdrake disabled it earlier)";
    else if (step.do === "enable" && rule.resume) what = "will be enabled and its tag removed";
    else if (step.do === "enable" && rule.state === "DISABLED") what += " (not disabled by Yumdrake)";
    return `${rule.name}, ${rule.state.toLowerCase()}, ${rule.schedule || "event pattern"}: ${what}`;
  });
  const managed = step.managed_rules ?? [];
  return {
    headline: `${verb} ${noun(rules.length, "EventBridge rule", "EventBridge rules")} on bus ${step.bus ?? "default"}`,
    details: [
      ...lines,
      ...(managed.length > 0 ? [`Left alone because an AWS service manages them: ${managed.join(", ")}`] : []),
      ...(step.unsupported_rules ?? []).map(
        (rule) => `${rule.name} is in state ${rule.state}: left alone, its state cannot be put back by enabling it`,
      ),
      "Not covered by Restore; a job with do: enable switches the rules back on.",
    ],
  };
}

/** family:revision of a task definition ARN. */
const taskDefinitionName = (arn: string | undefined) =>
  (arn ?? "").replace(/^.*task-definition\//, "");

const ONE_OFF_REVISION = "a one-off task definition revision is registered for this task";

function runTaskWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const name = taskDefinitionName(step.task_definition);
  const entrypoint = step.entrypoint?.length ? step.entrypoint : undefined;
  return {
    headline: `Run ${JSON.stringify((step.command ?? []).map((item, index) => (step.fill_in?.includes(`command[${index}]`) ? shownOutputs(item) : item)))} in container "${step.container ?? ""}"`,
    details: [
      ...(entrypoint ? [`Entrypoint: ${JSON.stringify(entrypoint)}`] : []),
      step.new_revision
        ? `Runs a new revision of ${name} with image ${step.image ?? ""}`
        : entrypoint
          ? `Runs a copy of ${name}`
          : `Runs task definition ${name} as it is now`,
      ...(entrypoint ? [ONE_OFF_REVISION] : []),
      NOT_RESTORED,
    ],
  };
}

const lineCount = (count: number) => `${count} ${count === 1 ? "line" : "lines"}`;

const logGroupList = (groups: PlanLogGroup[]) =>
  groups.map((g) => `${g.group} (${g.region})`).join(", ");

function logCheckWords(step: PlanStep): Pick<StepDescription, "headline" | "details"> {
  const allowed = step.max_matches ?? 0;
  const limit = allowed > 0 ? `more than ${lineCount(allowed)} match` : "any line matches";
  const groups = step.log_groups ?? [];
  const where = step.logs_from_task_definition
    ? [
        "Log groups: those of the service's task definition, read when the step starts",
        groups.length > 0
          ? `Found there now: ${logGroupList(groups)}`
          : "None found there now; the step fails if there is still none when it starts",
      ]
    : [`${groups.length === 1 ? "Log group" : "Log groups"}: ${logGroupList(groups)}`];
  return {
    headline: `Watch the log for ${formatDuration(step.watch ?? 0)} and fail if ${limit} "${step.pattern ?? ""}"`,
    details: [
      ...where,
      "Up to 5 matching lines are copied into the run log, which everyone who can see the run can read.",
    ],
  };
}

/** The record, its zone (name, id, public or private) as a route53-record plan names it. */
function recordWhere(record: PlannedRecord | undefined): string {
  const zone = record ? `${record.zone_name} (${record.zone}, ${record.private ? "private" : "public"})` : "";
  return `record ${record?.name ?? ""} (${record?.type ?? ""}) in zone ${zone}`;
}

/** One row per set identifier of a weighted record, in the plan's order: its weight now and after, or "unchanged" after when the step leaves it. */
function weightTable(record: PlannedRecord | undefined): NonNullable<StepDescription["table"]> {
  const changed = new Map((record?.changes ?? []).map((change) => [change.before.set_identifier ?? "", change]));
  const others = new Map((record?.others ?? []).map((other) => [other.set_identifier, other.weight]));
  return {
    columns: ["Set identifier", "Now", "After"],
    rows: (record?.set_identifiers ?? []).map((set) => {
      const change = changed.get(set);
      if (change) return [set, String(change.before.weight ?? ""), String(change.after.weight ?? "")];
      return [set, String(others.get(set) ?? ""), "unchanged"];
    }),
  };
}

/** The account inside a CloudFront distribution ARN (arn:aws:cloudfront::<account>:distribution/<id>), if it is one. */
function distributionAccount(distribution: string | undefined): string | undefined {
  return /^arn:[^:]*:cloudfront::(\d{12}):distribution\//.exec(distribution ?? "")?.[1];
}

/** A text the plan kept for the run to fill in: its doubled braces stand for single ones, and {steps.x.y} stays as written. */
function shownOutputs(text: string): string {
  return text.replace(/\{\{|\}\}/g, (pair) => pair[0] ?? "");
}

/** Plain words for each kind of generic step in a plan, with how it may be tried again; the exact sentences are what the plan panel shows. */
export function describeStep(step: PlanStep): StepDescription {
  const described = describeAction(step);
  const filled = (step.fill_in ?? []).map((field) => `${field}: filled in during the run`);
  const words = filled.length > 0 ? { ...described, details: [...described.details, ...filled] } : described;
  const details = [...words.details];
  if (step.retry) {
    const wait =
      step.retry.wait > 0 ? `waiting ${formatDuration(step.retry.wait)} before each new try` : "without waiting";
    details.push(`If it fails it is tried up to ${step.retry.attempts} times in all, ${wait}.`);
  }
  if (step.allow_failure) {
    details.push("If it fails the run goes on, and the steps that need it run anyway.");
  }
  return details.length === words.details.length ? words : { ...words, details };
}

type PlanScan = NonNullable<PlanStep["scan"]>;

const SEVERITY_ORDER = ["critical", "high", "medium", "low", "informational", "undefined", "untriaged"];

/** "2 critical, 5 high": the non-zero counts, the known severities first in order, any others after them. */
function countWords(counts: Record<string, number>): string {
  const known = SEVERITY_ORDER.filter((key) => (counts[key] ?? 0) > 0);
  const others = Object.keys(counts)
    .filter((key) => !SEVERITY_ORDER.includes(key) && (counts[key] ?? 0) > 0)
    .sort();
  return [...known, ...others].map((key) => `${counts[key]} ${key}`).join(", ");
}

/** "groups a, b and users x, y (2 approvals)": who the gate asks; "" when it names nobody. */
function approverWords(approve: NonNullable<PlanScan["gate"]["approve"]>, required?: number): string {
  const parts = [];
  if (approve.groups && approve.groups.length > 0) parts.push(`groups ${approve.groups.join(", ")}`);
  if (approve.users && approve.users.length > 0) parts.push(`users ${approve.users.join(", ")}`);
  const who = parts.join(" and ");
  return who && required && required > 1 ? `${who} (${required} approvals)` : who;
}

/** The line that says what ECR's signing record of the image shows, read before the scan gate. */
function signingDetail(signing: NonNullable<PlanStep["signing"]>): string {
  const { profile, wait, status, reason } = signing;
  switch (status) {
    case "complete":
      return `Signed by ${profile}: ECR's signing record is COMPLETE.`;
    case "pending":
      return `ECR is still signing the image for ${profile}; the leg ${wait && wait > 0 ? `waits up to ${formatDuration(wait)}` : "waits for it"}.`;
    case "failed":
    case "missing":
      return `Not signed by ${profile}${reason ? `: ${reason.replace(/\.$/, "")}` : ""}.`;
    default:
      return `Signing record of ${profile} was not read (see the plan's checks).`;
  }
}

const SOURCE_LABELS: Record<string, string> = { ecr: "ECR", snyk: "Snyk" };

function sourceLabel(source: string): string {
  return SOURCE_LABELS[source] ?? source;
}

/** What one source said: its status and reason, then its counts. */
function sourceLine(seen: NonNullable<PlanScan["sources"]>[number]): string {
  const counts = countWords(seen.counts ?? {});
  const said = [seen.status ?? "not read", seen.reason].filter(Boolean).join(", ");
  return `${sourceLabel(seen.source)}: ${said}${counts ? ` (${counts})` : ""}`;
}

function scanDetails(scan: PlanScan): string[] {
  const gate = scan.gate;
  const gateParts = [];
  if (gate.fail_on) gateParts.push(`fails on ${gate.fail_on} or worse`);
  const who = gate.approve ? approverWords(gate.approve, gate.required) : "";
  if (gate.approve_on && who) gateParts.push(`asks ${who} for approval on ${gate.approve_on} or worse`);
  if (gate.wait && gate.wait > 0) gateParts.push(`waits up to ${formatDuration(gate.wait)} for a scan`);
  gateParts.push(`an unscanned image ${gate.allow_unscanned ? "is allowed" : "fails"}`);
  const details = [`Scan gate: ${gateParts.join("; ")}`];
  // An ECR-only gate reads as it always did: no sources line and no per-source lines.
  if (gate.sources?.some((source) => source !== "ecr")) details.push(`Sources: ${gate.sources.map(sourceLabel).join(", ")}`);
  if (scan.status === "pending") {
    details.push("Not scanned yet: the leg waits for the scan.");
  } else if (scan.status === undefined) {
    details.push("Scan findings were not read (see the plan's checks).");
  } else {
    const counts = countWords(scan.counts ?? {});
    details.push(`Scan: ${scan.reason ?? ""} (${counts || "no findings"})`);
  }
  if (scan.sources && scan.sources.length > 1) details.push(...scan.sources.map(sourceLine));
  if ((scan.truncated ?? 0) > 0) details.push(`${scan.truncated} more findings are not listed.`);
  return details;
}

/** The findings of a scan as a table; each CVE carries its source when the gate reads more than one. */
function scanFindingsTable(scan: PlanScan | undefined): Pick<StepDescription, "table"> {
  const findings = scan?.findings ?? [];
  if (findings.length === 0) return {};
  const tagged = (scan?.gate.sources?.length ?? 0) > 1;
  return {
    table: {
      columns: ["CVE", "Severity", "Package", "Fixed in"],
      rows: findings.map((finding) => [
        tagged ? `${finding.cve} [${finding.source || "ecr"}]` : finding.cve,
        finding.severity,
        `${finding.package ?? ""} ${finding.version ?? ""}`.trim(),
        finding.fixed_version || "no fix known",
      ]),
    },
  };
}

function describeAction(step: PlanStep): StepDescription {
  const base = { name: step.name, use: step.use };
  const unreadable = step.unreadable
    ? "The plan could not read what this step works on; see the failed checks."
    : undefined;
  switch (step.use) {
    case "s3-action":
      return { ...base, ...s3ActionWords(step), unreadable };
    case "ecr-promote": {
      const digest = (step.digest ?? "").replace(/^sha256:/, "");
      const image = `Image sha256:${digest.slice(0, 12)}, ${formatBytes(step.bytes ?? 0)}`;
      const details = step.tag ? [`The tag ${step.tag} is put on it too.`] : [];
      for (const region of step.regions ?? []) {
        const line = `Also copied into ${region.to} (${region.region}): ${region.outcome === "already there" ? "already there" : "will be copied"}`;
        details.push(
          region.tag_was
            ? `${line}; ${step.tag ? `tag ${step.tag} moves` : "the tag moves"} from sha256:${region.tag_was.replace(/^sha256:/, "").slice(0, 12)}`
            : line,
        );
      }
      if (step.signing) details.push(signingDetail(step.signing));
      if (step.scan) details.push(...scanDetails(step.scan));
      details.push("The images already in the repository are never removed, and the version tag is never overwritten.", NOT_RESTORED);
      return {
        ...base,
        headline: `Copy ${step.from ?? ""} (read with account ${step.from_account ?? ""}, region ${step.from_region ?? ""}) into ${step.to ?? ""}`,
        emphasis: `${image}: ${step.outcome === "already there" ? "already there" : "will be copied"}`,
        details,
        ...scanFindingsTable(step.scan),
        unreadable,
      };
    }
    case "snyk-check": {
      const check = step.snyk_check;
      const reference = check?.reference.startsWith("sha256:")
        ? `@sha256:${check.reference.slice("sha256:".length, "sha256:".length + 12)}`
        : `:${check?.reference ?? ""}`;
      const digest = (step.digest ?? "").replace(/^sha256:/, "");
      const details = [];
      if (digest) details.push(`Image sha256:${digest.slice(0, 12)} in ${check?.account ?? ""} (${check?.region ?? ""})`);
      if (step.scan) details.push(...scanDetails(step.scan));
      details.push("Changes nothing: the image is only read, and nothing is copied or locked.");
      return {
        ...base,
        headline: check ? `Check ${check.repository}${reference} in Snyk` : "Check an image in Snyk",
        details,
        ...scanFindingsTable(step.scan),
        unreadable,
      };
    }
    case "slack-message":
      return { ...base, headline: `Post to ${step.channel ?? ""}: "${shownOutputs(step.text_shown ?? step.text ?? "")}"`, details: [], unreadable };
    case "git-checkout":
      return {
        ...base,
        headline: `Check out ${step.repo ?? ""} at ${step.ref ?? ""} into the workspace as "${step.to ?? ""}"`,
        details: step.commit
          ? [`Commit ${step.commit.slice(0, 12)}: the run builds exactly this commit, even if the branch moves before it starts.`]
          : [],
        unreadable,
      };
    case "run-code": {
      const where = step.path ? `"${step.path}"` : "the workspace root";
      const keep = step.keep && step.keep.length > 0 ? `, keep ${step.keep.join(", ")}` : "";
      const details = Object.entries(step.env ?? {}).map(
        ([name, value]) => `${name}=${step.fill_in?.includes(`env ${name}`) ? shownOutputs(value) : value}`,
      );
      if (step.cpu || step.memory) {
        details.push(
          [step.cpu ? `cpu ${step.cpu}` : "", step.memory ? `memory ${step.memory}` : ""]
            .filter(Boolean)
            .join(", "),
        );
      }
      if (step.cache) details.push(`cache ${step.cache}`);
      if (step.code_sha256) details.push(`code sha256 ${step.code_sha256.slice(0, 12)}`);
      details.push("The code is shown in the job definition.");
      return { ...base, headline: `Run ${step.image ?? ""} in ${where}${keep}`, details, unreadable };
    }
    case "terragrunt-plan":
      return { ...base, ...terragruntWords(step, false), unreadable };
    case "terragrunt-apply":
      return { ...base, ...terragruntWords(step, true), unreadable };
    case "helm-diff":
    case "helm-upgrade":
    case "helm-rollback":
    case "helm-uninstall":
      return { ...base, ...helmWords(step), unreadable };
    case "k8s-job":
    case "k8s-restart":
    case "k8s-scale":
    case "k8s-wait":
    case "k8s-shutdown":
    case "k8s-resume":
    case "k8s-apply":
    case "k8s-cronjob":
      return { ...base, ...k8sWords(step), unreadable };
    case "eks-nodegroup":
    case "eks-addon":
      return { ...base, ...eksWords(step), unreadable };
    case "s3-publish": {
      const lastFiles = step.last && step.last.length > 0 ? `; uploaded last: ${step.last.join(", ")}` : "";
      const details = (step.cache_control ?? []).map((rule) => `Cache-Control for ${rule.match}: ${rule.value}`);
      if (step.allow_shrink) details.push("The new tree may be much smaller than the one now published.");
      if (step.replace_all) details.push("replace_all: every file is uploaded, whether or not the same one is already published.");
      details.push("The files to change are known after the build, when the step runs.");
      details.push("The files it replaces or removes are saved first, so the previous site can be put back.");
      return {
        ...base,
        headline: `Publish workspace "${step.from ?? ""}" to ${step.to ?? ""}${step.to_account ? ` with account ${step.to_account}` : ""}; removes files not in the new tree: ${step.delete ? "yes" : "no"}${lastFiles}`,
        details,
        unreadable,
      };
    }
    case "restore-publish": {
      const restore = step.restore;
      const left = restore?.left ?? [];
      const details = left.slice(0, 10).map((file) => `Left alone: ${file.key}: ${file.reason}`);
      if (restore && restore.left_alone > Math.min(left.length, 10)) {
        details.push(`and ${restore.left_alone - Math.min(left.length, 10)} more files are left alone`);
      }
      details.push("The files it replaces or removes are saved first, so this restore can be restored too.");
      details.push("The live files are compared again when the step runs; a file that changed since stays as it is.");
      return {
        ...base,
        headline: `Put the site at ${step.to ?? ""} back as run #${restore?.source_run ?? ""} found it${withAccount(step.to_account, "written")}`,
        emphasis: restore
          ? `${restore.put_back} files put back, ${restore.remove} removed, ${restore.left_alone} left alone`
          : undefined,
        details,
        unreadable,
      };
    }
    case "ec2-action":
      return { ...base, ...ec2Words(step), unreadable };
    case "rds-action":
      return { ...base, ...rdsWords(step), unreadable };
    case "ssm-command":
      return { ...base, ...ssmCommandWords(step), unreadable };
    case "asg-action":
      return { ...base, ...asgWords(step), unreadable };
    case "lambda-deploy":
      return { ...base, ...lambdaDeployWords(step), unreadable };
    case "lambda-invoke":
      return { ...base, ...lambdaInvokeWords(step), unreadable };
    case "github-workflow":
      return { ...base, ...githubWorkflowWords(step), unreadable };
    case "http-request":
      return { ...base, ...httpRequestWords(step), unreadable };
    case "lambda-alias":
      return { ...base, ...lambdaAliasWords(step), unreadable };
    case "lambda-shift":
      return { ...base, ...lambdaShiftWords(step), unreadable };
    case "lambda-check":
      return { ...base, ...lambdaCheckWords(step), unreadable };
    case "restore-lambda":
      return { ...base, ...restoreLambdaWords(step), unreadable };
    case "events-rule":
      return { ...base, ...eventsWords(step), unreadable };
    case "ecs-scale":
      return {
        ...base,
        headline: `Set the service to ${sizes(step.set?.min, step.set?.max, step.set?.desired)}`,
        details: [NOT_RESTORED],
        unreadable,
      };
    case "ecs-run-task":
      return { ...base, ...runTaskWords(step), unreadable };
    case "log-check":
      return { ...base, ...logCheckWords(step), unreadable };
    case "cf-invalidation": {
      const paths = (step.paths ?? []).join(", ");
      const several = step.distributions && step.distributions.length > 0 ? step.distributions : undefined;
      return {
        ...base,
        headline: several
          ? `Invalidate ${paths} on distributions ${several.map((arn) => `${arn}${withAccount(distributionAccount(arn), "invalidated")}`).join(", ")}`
          : `Invalidate ${paths} on distribution ${step.distribution ?? ""}${withAccount(distributionAccount(step.distribution), "invalidated")}`,
        details: [],
        unreadable,
      };
    }
    case "cf-origin": {
      const pin = step.cf_origin;
      const group = (isGroup?: boolean) => (isGroup ? " (origin group)" : "");
      const where = `behaviour ${pin?.behaviour ?? ""} of distribution ${step.distribution ?? ""}${withAccount(distributionAccount(step.distribution), "changed")}`;
      if (pin?.unchanged)
        return {
          ...base,
          headline: `The behaviour already uses origin "${pin.target}"; the step changes nothing`,
          details: [`Behaviour ${pin.behaviour} of distribution ${step.distribution ?? ""}.`, NOT_RESTORED],
          unreadable,
        };
      return {
        ...base,
        headline: `Switch ${where} from origin ${pin?.now ?? ""}${group(pin?.now_group)} to origin ${pin?.target ?? ""}${group(pin?.target_group)}`,
        details: [
          "Only that behaviour's origin changes; the rest of the configuration is sent back as it was read, with the version the plan read.",
          "If somebody changed the distribution since the plan, the step is refused. It then waits until the distribution is deployed.",
          "Restore points it back, unless somebody switched it since.",
        ],
        unreadable,
      };
    }
    case "restore-cf-origin": {
      const restore = step.restore_cf_origin;
      const group = (isGroup?: boolean) => (isGroup ? " (origin group)" : "");
      return {
        ...base,
        headline: `Point behaviour ${restore?.behaviour ?? ""} of distribution ${step.distribution ?? ""} back at origin ${restore?.back_to ?? ""}${group(restore?.back_to_group)}`,
        details: [
          `Run #${restore?.source_run ?? ""} switched it to origin ${restore?.set_origin ?? ""}${group(restore?.set_group)}.`,
          "If somebody switched it since, it is left as it is.",
        ],
        unreadable,
      };
    }
    case "route53-record": {
      const record = step.route53;
      const where = recordWhere(record);
      const account = withAccount(record?.account, "changed");
      if (record?.unchanged) {
        if (record.mode === "alias") {
          const target = record.changes?.[0]?.after.alias_target?.dns_name;
          return {
            ...base,
            headline: target
              ? `The record already points at "${target}"; the step changes nothing`
              : "The record already points at its new target; the step changes nothing",
            details: [NOT_RESTORED],
            unreadable,
          };
        }
        return {
          ...base,
          headline: `The record already has these weights; the step changes nothing: ${where}${account}`,
          table: weightTable(record),
          details: [NOT_RESTORED],
          unreadable,
        };
      }
      if (record?.mode === "alias") {
        const change = record.changes?.[0];
        return {
          ...base,
          headline: `Change the alias target of ${where}${account} from "${change?.before.alias_target?.dns_name ?? ""}" to "${change?.after.alias_target?.dns_name ?? ""}"`,
          details: ["Restore points it back, unless somebody changed it since."],
          unreadable,
        };
      }
      return {
        ...base,
        headline: `Change the weights of ${where}${account}`,
        table: weightTable(record),
        details: ["Restore puts the weights back, unless somebody changed them since."],
        unreadable,
      };
    }
    case "restore-route53-record": {
      const record = step.route53;
      const source = step.restore_route53;
      const isAlias = record?.mode === "alias";
      const details = isAlias
        ? [`Points at "${record.changes?.[0]?.before.alias_target?.dns_name ?? ""}" now, "${record.changes?.[0]?.after.alias_target?.dns_name ?? ""}" after.`]
        : [];
      return {
        ...base,
        headline: `Put ${recordWhere(record)} back as it was before run #${source?.source_run ?? ""}${withAccount(record?.account, "changed")}`,
        table: isAlias ? undefined : weightTable(record),
        details: [...details, `The plan fails, and nothing is touched, if the record changed since run #${source?.source_run ?? ""}.`],
        unreadable,
      };
    }
    case "terraducktel-plan":
    case "terraducktel-drift":
      return { ...base, ...terraDuckTelWords(step), unreadable };
    case "terraducktel-apply":
      if (!step.not_restored) return { ...base, ...terraDuckTelWords(step), unreadable };
      return {
        ...base,
        headline: step.not_restored ? `Terraform applied by ${step.name} is not restored` : `${step.use} ${step.name}`,
        details: step.not_restored ? [step.not_restored] : [],
        unreadable,
      };
    case "verify":
      return {
        ...base,
        headline: step.health
          ? `Check the health address ${step.url ?? ""} answers${step.expect_status ? ` ${step.expect_status}` : ""}${step.expect_text ? ` and contains "${step.expect_text}"` : ""}`
          : step.url
          ? `Check that ${step.url} answers${step.expect_status ? ` ${step.expect_status}` : ""}${step.expect_text ? ` and contains "${step.expect_text}"` : ""}`
          : "Check that the service is healthy",
        details: [],
        unreadable,
      };
    default:
      return { ...base, headline: `${step.use} ${step.name}`, details: [], unreadable };
  }
}
