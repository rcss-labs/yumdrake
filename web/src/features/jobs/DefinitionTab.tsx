import { errorMessage } from "../../api/client";
import type { JobDefinition, JobDetail, JobNeed, JobStep } from "../../api/types";
import {
  Button,
  Card,
  CodeBlock,
  Facts,
  Note,
  ProblemList,
  Tag,
} from "../../ui";
import { formatAgo, formatDuration, shortCommit } from "./jobFormat";
import { useSyncJob } from "./jobQueries";

interface DefinitionTabProps {
  job: JobDetail;
  routeId: string;
  canSync: boolean;
}

function needText(need: JobNeed) {
  return need.scope === "service"
    ? `After ${need.step}, per service`
    : `After ${need.step}, the whole step`;
}

const list = (items: string[] | undefined) => (items ?? []).join(", ");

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
  if (step.behaviour) facts.push(`Behaviour: ${step.behaviour}`);
  if (step.origin) facts.push(`Switches to origin: ${step.origin}`);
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

function stepFacts(step: JobStep): string[] {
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

/** The steps of one of the blocks that run after the run, as the Definition tab lists them. */
function AfterStepsCard({
  title,
  note,
  steps,
  groupLabel,
}: {
  title: string;
  note?: string;
  steps: JobStep[];
  groupLabel: (id: string) => string;
}) {
  return (
    <Card className="job-section">
      <h2>{title}</h2>
      {note && <p className="job-sub">{note}</p>}
      <ul className="job-list">
        {steps.map((step) => (
          <li key={step.name} aria-label={step.name}>
            <div className="job-step-head">
              <span className="mono job-name">{step.name}</span>
              <Tag className="mono">{step.use}</Tag>
            </div>
            <div className="job-sub">Group: {groupLabel(step.group)}</div>
            {stepFacts(step).map((text) => (
              <div key={text} className="job-sub">
                {text}
              </div>
            ))}
          </li>
        ))}
      </ul>
    </Card>
  );
}

/** The webhook's host only: its path or query can hold a token. */
function webhookHost(url: string) {
  try {
    return new URL(url).host;
  } catch {
    return "an address that cannot be read";
  }
}

function notifyFacts(definition: JobDefinition): string[] {
  const facts = [
    definition.notify_on && definition.notify_on.length > 0
      ? `Notifies on: ${list(definition.notify_on)}`
      : "Notifies on: every event",
  ];
  if (definition.webhook)
    facts.push(
      `Webhook: ${webhookHost(definition.webhook.url)}${definition.webhook.secret ? `, signed with ${definition.webhook.secret}` : ""}`,
    );
  return facts;
}

export function DefinitionTab({ job, routeId, canSync }: DefinitionTabProps) {
  const sync = useSyncJob(routeId);
  const definition = job.definition;
  const groups = definition?.groups ?? [];
  const steps = definition?.steps ?? [];
  const failureSteps = definition?.on_failure?.steps ?? [];
  const restoresOnFailure = definition?.on_failure?.restore === true;
  const successSteps = definition?.on_success?.steps ?? [];
  const alwaysSteps = definition?.always?.steps ?? [];
  const groupLabel = (id: string) =>
    groups.find((group) => group.id === id)?.label ?? id;

  return (
    <div className="job-definition">
      <div className="job-toolbar">
        <Facts
          className="job-sources"
          items={[
            {
              label: "Repository",
              value: <span className="mono">{job.repo}</span>,
            },
            {
              label: "Branch",
              value: <span className="mono">{job.branch}</span>,
            },
            { label: "Path", value: <span className="mono">{job.path}</span> },
            {
              label: "Commit",
              value: job.commit ? (
                <span className="mono">{shortCommit(job.commit)}</span>
              ) : (
                "None yet"
              ),
            },
            { label: "Synced", value: formatAgo(job.synced_at) },
            { label: "Checked", value: formatAgo(job.checked_at) },
          ]}
        />
        {canSync && (
          <div className="job-sync">
            <Button
              size="sm"
              loading={sync.isPending}
              onClick={() => sync.mutate()}
            >
              Re-read from GitHub
            </Button>
            {sync.isError && (
              <span className="job-sync-error" role="alert">
                {errorMessage(sync.error)}
              </span>
            )}
          </div>
        )}
      </div>
      <p className="job-sub">Edited in git, read-only here.</p>

      {!job.runnable && (
        <Note tone="error">
          This job cannot be run.{" "}
          {job.sync_error || "No good version of the file has been read yet."}
        </Note>
      )}
      {job.runnable && job.sync_error !== "" && (
        <Note tone="warning">
          The last read from GitHub failed, so the stored version is shown.{" "}
          {job.sync_error}
        </Note>
      )}
      {job.pending_folder !== "" && (
        <Note tone="warning" className="job-pending-folder">
          The file names folder {job.pending_folder}; the job stays in{" "}
          {job.folder || "no folder"} until someone who may manage jobs in both
          folders accepts the move. Pressing Re-read from GitHub does that for a
          person who may.
          {sync.data?.folder_move?.status === "pending" && (
            <>
              {" "}
              You pressed it, but you may not manage jobs in both folders, so
              the job did not move.
            </>
          )}
        </Note>
      )}
      {job.problems.length > 0 && (
        <Note tone="warning" className="job-problems">
          <p>
            {job.commit ? (
              <>
                The last good version (
                <span className="mono">{shortCommit(job.commit)}</span>) is
                still in use.
              </>
            ) : (
              <>No good version has been read yet.</>
            )}{" "}
            The newest commit
            {job.problems_commit && (
              <>
                {" "}
                (
                <span className="mono">{shortCommit(job.problems_commit)}</span>
                )
              </>
            )}{" "}
            has these problems:
          </p>
          <ProblemList problems={job.problems} />
        </Note>
      )}

      {definition && (
        <div className="job-columns">
          <Card className="job-section">
            <h2>Groups</h2>
            {groups.length === 0 && (
              <p className="job-sub">This job has no groups.</p>
            )}
            <ul className="job-list">
              {groups.map((group) => (
                <li key={group.id} aria-label={group.label}>
                  <div className="job-name">{group.label}</div>
                  <div className="job-services">
                    {(group.services ?? []).map((service) => (
                      <span key={service} className="mono">
                        {service}
                      </span>
                    ))}
                  </div>
                </li>
              ))}
            </ul>
          </Card>
          <Card className="job-section">
            <h2>Notifications</h2>
            {notifyFacts(definition).map((text) => (
              <div key={text} className="job-sub">
                {text}
              </div>
            ))}
          </Card>
          <Card className="job-section">
            <h2>Steps</h2>
            {steps.length === 0 && (
              <p className="job-sub">This job has no steps.</p>
            )}
            <ul className="job-list">
              {steps.map((step) => (
                <li key={step.name} aria-label={step.name}>
                  <div className="job-step-head">
                    <span className="mono job-name">{step.name}</span>
                    <Tag className="mono">{step.use}</Tag>
                  </div>
                  <div className="job-sub">Group: {groupLabel(step.group)}</div>
                  {stepFacts(step).map((text) => (
                    <div key={text} className="job-sub">
                      {text}
                    </div>
                  ))}
                </li>
              ))}
            </ul>
          </Card>
          {(failureSteps.length > 0 || restoresOnFailure) && (
            <Card className="job-section">
              <h2>If the run fails</h2>
              {restoresOnFailure && (
                <p className="job-sub">
                  Restores what the run changed, as the person who asked for it.
                </p>
              )}
              <ul className="job-list">
                {failureSteps.map((step) => (
                  <li key={step.name} aria-label={step.name}>
                    <div className="job-step-head">
                      <span className="mono job-name">{step.name}</span>
                      <Tag className="mono">{step.use}</Tag>
                    </div>
                    <div className="job-sub">
                      Group: {groupLabel(step.group)}
                    </div>
                    {stepFacts(step).map((text) => (
                      <div key={text} className="job-sub">
                        {text}
                      </div>
                    ))}
                  </li>
                ))}
              </ul>
            </Card>
          )}
          {successSteps.length > 0 && (
            <AfterStepsCard
              title="When the run succeeds"
              steps={successSteps}
              groupLabel={groupLabel}
            />
          )}
          {alwaysSteps.length > 0 && (
            <AfterStepsCard
              title="In every case"
              note="Runs after the steps above, whatever the outcome (not after a cancel)."
              steps={alwaysSteps}
              groupLabel={groupLabel}
            />
          )}
        </div>
      )}

      {job.source !== "" && (
        <CodeBlock label="Job file">{job.source}</CodeBlock>
      )}
    </div>
  );
}
