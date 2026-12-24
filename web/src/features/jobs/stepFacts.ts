import type {
  JobLambdaCheck,
  JobLambdaStep,
  JobLambdaTarget,
  JobNeed,
  JobStep,
} from "../../api/types";
import { formatDuration } from "./jobFormat";

function needText(need: JobNeed) {
  return need.scope === "service"
    ? `After ${need.step}, per service`
    : `After ${need.step}, the whole step`;
}

const list = (items: string[] | undefined) => (items ?? []).join(", ");

function lambdaTargetText(to: JobLambdaTarget): string {
  if (to.version) return `version ${to.version}`;
  if (to.alias) return `alias ${to.alias}`;
  return `the version of step ${to.step ?? ""}`;
}

function lambdaCheckFacts(check: JobLambdaCheck): string[] {
  const facts: string[] = [];
  if (check.window) facts.push(`Window: ${formatDuration(check.window)}`);
  const conditions: string[] = [];
  if (check.max_error_rate !== undefined)
    conditions.push(`error rate at most ${check.max_error_rate}%`);
  if (check.max_throttles !== undefined)
    conditions.push(`throttles at most ${check.max_throttles}`);
  if (check.max_p99_ms !== undefined)
    conditions.push(`p99 at most ${check.max_p99_ms} ms`);
  if (check.max_iterator_age_ms !== undefined)
    conditions.push(`iterator age at most ${check.max_iterator_age_ms} ms`);
  if (check.alarms && check.alarms.length > 0)
    conditions.push(
      `alarms ${list(check.alarms)}${check.allow_insufficient_data ? " (insufficient data allowed)" : ""}`,
    );
  if (check.min_invocations !== undefined)
    conditions.push(
      check.min_invocations > 0
        ? `at least ${check.min_invocations} ${check.min_invocations === 1 ? "invocation" : "invocations"}`
        : "no traffic needed",
    );
  if (conditions.length > 0)
    facts.push(`Conditions: ${conditions.join(", ")}`);
  if (check.wait) facts.push("Waits until the check passes");
  return facts;
}

/** The function selector and the fields of lambda-alias, lambda-shift and lambda-check. */
function lambdaFacts(lambda: JobLambdaStep): string[] {
  const facts: string[] = [];
  const functions = lambda.functions ?? [];
  if (functions.length === 1) facts.push(`Function: ${functions[0]}`);
  else if (functions.length > 1) facts.push(`Functions: ${list(functions)}`);
  if (lambda.to) facts.push(`To: ${lambdaTargetText(lambda.to)}`);
  if (lambda.steps && lambda.steps.length > 0)
    facts.push(`Steps: ${lambda.steps.map((percent) => `${percent}%`).join(" → ")}`);
  if (lambda.interval) facts.push(`Interval: ${formatDuration(lambda.interval)}`);
  if (lambda.check) facts.push(...lambdaCheckFacts(lambda.check));
  return facts;
}

/** What the step does, field by field. Code is never printed; only its length. */
function actionFacts(step: JobStep): string[] {
  const account = (value: string | undefined) =>
    value ? ` (account ${value})` : "";
  const facts: string[] = [];
  if (step.do) facts.push(`Does: ${step.do}`);
  if (step.repo) facts.push(`Repository: ${step.repo}`);
  if (step.workflow) facts.push(`Workflow: ${step.workflow}`);
  if (step.ref) facts.push(`Ref: ${step.ref}`);
  if (step.fallback_ref)
    facts.push(`If that ref is missing: ${step.fallback_ref}`);
  for (const [name, value] of Object.entries(step.inputs ?? {}))
    facts.push(`Input: ${name}=${value}`);
  if (step.from) facts.push(`From: ${step.from}${account(step.from_account)}`);
  if (step.from_region) facts.push(`From region: ${step.from_region}`);
  if (step.tag) facts.push(`Extra tag: ${step.tag}`);
  if (step.to) facts.push(`To: ${step.to}${account(step.to_account)}`);
  if (step.alias) facts.push(`Alias: ${step.alias}`);
  if (step.payload) facts.push(`Payload: ${step.payload}`);
  if (step.qualifier) facts.push(`Qualifier: ${step.qualifier}`);
  if (step.method) facts.push(`Method: ${step.method}`);
  for (const [name, value] of Object.entries(step.headers ?? {}))
    facts.push(`Header: ${name}: ${value}`);
  if (step.body) facts.push(`Body: ${step.body}`);
  if (step.use !== "log-check" && (step.min || step.max || step.desired))
    facts.push(
      `Sets: ${[step.min && `min ${step.min}`, step.max && `max ${step.max}`, step.desired && `desired ${step.desired}`].filter(Boolean).join(", ")}`,
    );
  if (step.command && step.command.length > 0)
    facts.push(`Command: ${JSON.stringify(step.command)}`);
  if (step.container) facts.push(`Container: ${step.container}`);
  if (step.pattern) facts.push(`Pattern: ${step.pattern}`);
  if (step.use === "log-check") {
    if (step.watch)
      facts.push(`Watches the log for ${formatDuration(step.watch)}`);
    const allowed = Number(step.max ?? 0);
    facts.push(
      allowed > 0
        ? `At most ${allowed} matching ${allowed === 1 ? "line" : "lines"} allowed`
        : "No matching line allowed",
    );
  }
  if (step.target) facts.push(`Target: ${step.target}`);
  if (step.account) facts.push(`Account: ${step.account}`);
  if (step.max_objects) facts.push(`At most ${step.max_objects} objects`);
  if (step.image) facts.push(`Image: ${step.image}`);
  if (step.path) facts.push(`Path: ${step.path}`);
  if (step.helm) {
    const helm = step.helm;
    facts.push(`Cluster: ${helm.cluster}`, `Namespace: ${helm.namespace}`, `Release: ${helm.release}`);
    if (helm.chart) facts.push(`Chart: ${helm.chart}`);
    if (helm.repo) facts.push(`Chart repository: ${helm.repo}`);
    if (helm.version) facts.push(`Version: ${helm.version}`);
    if (helm.values && helm.values.length > 0) facts.push(`Values: ${list(helm.values)}`);
    const setKeys = Object.keys(helm.set ?? {});
    if (setKeys.length > 0) facts.push(`Sets: ${list(setKeys)}`);
    if (helm.revision) facts.push(`Revision: ${helm.revision}`);
  }
  if (step.k8s) {
    const k8s = step.k8s;
    facts.push(`Cluster: ${k8s.cluster}`, `Namespace: ${k8s.namespace}`);
    if (k8s.workload) facts.push(`Workload: ${k8s.workload}`);
    if (k8s.replicas !== undefined) facts.push(`Replicas: ${k8s.replicas}`);
    if (k8s.min !== undefined) facts.push(`Min: ${k8s.min}`);
    if (k8s.max !== undefined) facts.push(`Max: ${k8s.max}`);
    if (k8s.workloads && k8s.workloads.length > 0) facts.push(`Workloads: ${list(k8s.workloads)}`);
    if (k8s.condition) facts.push(`Condition: ${k8s.condition}`);
    if (k8s.selector) facts.push(`Selector: ${k8s.selector}`);
    if (k8s.manifest) facts.push(`Manifest: ${k8s.manifest}`);
    if (k8s.from_cronjob) facts.push(`From CronJob: ${k8s.from_cronjob}`);
    if (k8s.manifests) facts.push(`Manifests: ${k8s.manifests}`);
    if (k8s.kustomize) facts.push("Kustomize: yes");
    if (k8s.allow_prune) facts.push("Prune: allowed");
    if (k8s.cronjob) facts.push(`CronJob: ${k8s.cronjob}`);
    if (k8s.do) facts.push(`Does: ${k8s.do}`);
    if (k8s.wait) facts.push("Waits for the Job");
  }
  if (step.eks) {
    const eks = step.eks;
    facts.push(`Cluster: ${eks.cluster}`);
    if (eks.nodegroup) facts.push(`Node group: ${eks.nodegroup}`);
    if (eks.kubernetes_version) facts.push(`Kubernetes version: ${eks.kubernetes_version}`);
    if (eks.release_version) facts.push(`Release version: ${eks.release_version}`);
    if (eks.addon) facts.push(`Add-on: ${eks.addon}`);
    if (eks.version) facts.push(`Version: ${eks.version}`);
    if (eks.resolve_conflicts) facts.push(`Resolve conflicts: ${eks.resolve_conflicts}`);
  }
  if (step.lambda) facts.push(...lambdaFacts(step.lambda));
  if (step.all) facts.push("Every unit under the path");
  if (step.run_in) facts.push(`Run location: ${step.run_in}`);
  if (step.expect) facts.push(`Expect: ${step.expect}`);
  if (step.allow_destroy !== undefined)
    facts.push(`Allows destroy: ${step.allow_destroy ? "yes" : "no"}`);
  if (step.keep && step.keep.length > 0)
    facts.push(`Keeps: ${list(step.keep)}`);
  if (step.code) facts.push(`code: ${step.code.split("\n").length} lines`);
  for (const [name, value] of Object.entries(step.env ?? {}))
    facts.push(`Env: ${name}=${value}`);
  for (const [name, secret] of Object.entries(step.secrets ?? {}))
    facts.push(`Secret: ${name} ← ${secret}`);
  if (step.cpu) facts.push(`CPU: ${step.cpu}`);
  if (step.memory) facts.push(`Memory: ${step.memory}`);
  if (step.retries_on_interruption)
    facts.push(
      `Retries after an interruption: ${step.retries_on_interruption}`,
    );
  if (step.cache) facts.push(`Cache: ${step.cache}`);
  if (step.outputs && step.outputs.length > 0)
    facts.push(`Outputs: ${list(step.outputs)}`);
  if (step.delete !== undefined)
    facts.push(
      `Removes files not in the new tree: ${step.delete ? "yes" : "no"}`,
    );
  if (step.last && step.last.length > 0)
    facts.push(`Uploaded last: ${list(step.last)}`);
  for (const rule of step.cache_control ?? [])
    facts.push(`Cache-Control for ${rule.match}: ${rule.value}`);
  if (step.allow_shrink) facts.push("May publish a much smaller tree");
  if (step.replace_all) facts.push("Uploads every file, changed or not");
  if (step.distribution) facts.push(`Distribution: ${step.distribution}`);
  if (step.distributions && step.distributions.length > 0)
    facts.push(`Distributions: ${list(step.distributions)}`);
  if (step.behaviour) facts.push(`Behaviour: ${step.behaviour}`);
  if (step.origin) facts.push(`Switches to origin: ${step.origin}`);
  if (step.zone) facts.push(`Zone: ${step.zone}${account(step.zone_account)}`);
  if (step.record) facts.push(`Record: ${step.record} (${step.type ?? ""})`);
  if (step.weights)
    facts.push(
      `Weights: ${Object.entries(step.weights)
        .map(([set, weight]) => `${set} ${weight}`)
        .join(", ")}`,
    );
  if (step.alias_target)
    facts.push(
      `Alias target: ${step.alias_target.name}, zone ${step.alias_target.zone}, evaluate target health ${step.alias_target.evaluate_target_health ? "yes" : "no"}`,
    );
  if (step.paths && step.paths.length > 0)
    facts.push(`Invalidates: ${list(step.paths)}`);
  if (step.health) facts.push("Checks the health address of each service");
  if (step.url) facts.push(`URL: ${step.url}`);
  if (step.expect_status) facts.push(`Expects status ${step.expect_status}`);
  if (step.expect_text) facts.push(`Expects text: ${step.expect_text}`);
  if (step.channel) facts.push(`Channel: ${step.channel}`);
  if (step.text) facts.push(`Message: ${step.text}`);
  return facts;
}

export function stepFacts(step: JobStep): string[] {
  return [
    ...(step.include
      ? [
          `From include ${step.include.file}, as ${step.include.as} (its step ${step.include.step})`,
        ]
      : []),
    ...actionFacts(step),
    ...(step.when ? [`When ${step.when}`] : []),
    ...(step.needs ?? []).map(needText),
    ...(step.max_parallel > 0 ? [`Up to ${step.max_parallel} at a time`] : []),
    ...(step.timeout > 0 ? [`Timeout ${formatDuration(step.timeout)}`] : []),
    ...(step.retry
      ? [
          step.retry.wait > 0
            ? `Retry: up to ${step.retry.attempts} tries, waiting ${formatDuration(step.retry.wait)} before each new one`
            : `Retry: up to ${step.retry.attempts} tries, without waiting`,
        ]
      : []),
    ...(step.batch
      ? [
          step.batch.wait > 0
            ? `In batches of ${step.batch.size}, waiting ${formatDuration(step.batch.wait)} between batches`
            : `In batches of ${step.batch.size}`,
        ]
      : []),
    ...(step.allow_failure
      ? ["May fail: a failed leg does not fail the run (allow_failure)"]
      : []),
    ...(step.stable_for
      ? [`Healthy for ${formatDuration(step.stable_for)}`]
      : []),
    ...(step.count
      ? [
          step.use === "asg-action"
            ? `Starts ${step.count} ${step.count === 1 ? "instance" : "instances"} when nothing was recorded`
            : `Resumes to ${step.count} ${step.count === 1 ? "task" : "tasks"} when nothing was recorded`,
        ]
      : []),
  ];
}
