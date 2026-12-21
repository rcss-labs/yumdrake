import { canSomewhere } from "../../auth/permissions";
import { useMe } from "../../auth/session";
import { errorMessage } from "../../api/client";
import type { JobDefinition, JobDetail, JobStep } from "../../api/types";
import {
  Button,
  Card,
  CodeBlock,
  Facts,
  Note,
  ProblemList,
} from "../../ui";
import { useAssistant, useFeatureOn } from "../assistant/context";
import { S } from "../assistant/strings";
import { formatAgo, shortCommit } from "./jobFormat";
import { useSyncJob } from "./jobQueries";
import { StepList } from "./StepList";
import { StepsCard } from "./StepsFlow";

interface DefinitionTabProps {
  job: JobDetail;
  routeId: string;
  canSync: boolean;
}

const list = (items: string[] | undefined) => (items ?? []).join(", ");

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
      <StepList steps={steps} groupLabel={groupLabel} />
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
  const assistant = useAssistant();
  const me = useMe();
  const featureOn = useFeatureOn();
  const canAskAssistant = assistant.visible && featureOn("explain_sync") && canSomewhere(me, "use_assistant");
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
          {canAskAssistant && (
            <Button
              size="sm"
              onClick={() =>
                assistant.open({
                  task: "explain_sync",
                  context: { page: "job", job_id: job.id },
                })
              }
            >
              {S.explainSync}
            </Button>
          )}
        </Note>
      )}
      {job.pending_folder !== "" && (
        <Note tone="warning" className="job-pending-folder">
          {job.folder ? (
            <>
              The file names folder {job.pending_folder}; the job stays in{" "}
              {job.folder} until someone who may manage jobs in both folders
              accepts the move. Pressing Re-read from GitHub does that for a
              person who may.
            </>
          ) : (
            <>
              The file names folder {job.pending_folder}; the job has no folder
              until someone who may manage jobs in every folder and in{" "}
              {job.pending_folder} accepts the move. Pressing Re-read from
              GitHub does that for a person who may.
            </>
          )}
          {sync.data?.folder_move?.status === "pending" && (
            <>
              {" "}
              You pressed it, but you may not manage jobs in
              {job.folder
                ? " both folders"
                : ` every folder and in ${job.pending_folder}`}
              , so the job did not move.
            </>
          )}
        </Note>
      )}
      {job.problems.length > 0 && job.problems.every((problem) => problem.warning) && (
        <Note tone="warning" className="job-problems">
          <p>This job runs as it is; the file has these warnings:</p>
          <ProblemList problems={job.problems} />
        </Note>
      )}
      {job.problems.some((problem) => !problem.warning) && (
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

      {definition && <StepsCard steps={steps} groups={groups} />}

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
          {(failureSteps.length > 0 || restoresOnFailure) && (
            <Card className="job-section">
              <h2>If the run fails</h2>
              {restoresOnFailure && (
                <p className="job-sub">
                  Restores what the run changed, as the person who asked for it.
                </p>
              )}
              <StepList steps={failureSteps} groupLabel={groupLabel} />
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
