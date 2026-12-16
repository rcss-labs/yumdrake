import { useEffect, useRef } from "react";
import { isFinalRunState } from "../../api/types";
import type {
  AssistantCitation,
  Check,
  ConfigItem,
  Plan,
  PlanChild,
  PlanService,
  PlanStep,
  RunDetail,
  RunStep,
} from "../../api/types";
import { Card, DataTable, Loading, Note, Tag, type DataColumn } from "../../ui";
import { useAssistant } from "../assistant/context";
import { ChangeWindowNote } from "./ChangeWindowNote";
import { PlanSummaryCard } from "./PlanSummaryCard";
import { RequiredRuns } from "./RequiredRuns";
import { batchPlanText, describeStep, failedChecks, fallbackItems, taskNotes } from "./planModel";
import { afterPhases, phaseOf, phaseTitle } from "./phases";
import { useRunPlan } from "./queries";
import "./plan-panel.css";

const OPEN_STATES: RunDetail["state"][] = ["planned", "waiting_approval"];

function plural(count: number, one: string, many: string) {
  return `${count} ${count === 1 ? one : many}`;
}

function summaryLine(plan: Plan) {
  const changing = plan.services
    .flatMap((service) => service.config)
    .filter(
      (item) => item.change === "new" || item.change === "changed",
    ).length;
  const services = plural(plan.services.length, "service", "services");
  if (changing === 0) return `Plan: ${services}, no config files change`;
  return `Plan: ${services}, ${changing} ${changing === 1 ? "config file changes" : "config files change"}`;
}

function joinNames(names: string[]) {
  return names.length > 1
    ? `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`
    : (names[0] ?? "");
}

interface FallbackGroup {
  branch: string | undefined;
  version: string;
  services: string[];
}

// One group per (fallback branch, version) so each sentence names the right branch and version.
function groupFallbacks(
  found: ReturnType<typeof fallbackItems>,
): FallbackGroup[] {
  const groups = new Map<string, FallbackGroup>();
  for (const { service, item } of found) {
    const key = `${item.branch ?? ""}\u0000${service.version}`;
    const group = groups.get(key) ?? {
      branch: item.branch,
      version: service.version,
      services: [],
    };
    if (!group.services.includes(service.name))
      group.services.push(service.name);
    groups.set(key, group);
  }
  return [...groups.values()];
}

function fallbackSentence(group: FallbackGroup) {
  const from = group.branch ? `branch ${group.branch}` : "another branch";
  return `Env files for ${joinNames(group.services)} come from ${from} because branch ${group.version} does not exist`;
}

function CheckList({ checks }: { checks: Check[] }) {
  return (
    <ul className="plan-checks">
      {checks.map((check) => (
        <li key={`${check.name}/${check.service}`}>
          <strong>{check.name}</strong> for{" "}
          <span className="plan-mono">{check.service}</span>: {check.detail}
        </li>
      ))}
    </ul>
  );
}

function KeyList({ label, keys }: { label: string; keys: string[] }) {
  if (keys.length === 0) return null;
  return (
    <div className="plan-keys">
      <span className="plan-keys-label">{label}</span>
      {keys.map((key) => (
        <Tag key={key} className="plan-mono">
          {key}
        </Tag>
      ))}
    </div>
  );
}

/** Whether a config citation of the assistant names this file and key of this service. */
function citesConfigKey(citation: AssistantCitation | null, service: string, item: ConfigItem) {
  if (citation?.kind !== "config" || citation.service !== service || citation.file !== item.name) return false;
  const keys = item.keys;
  return keys != null && [...keys.added, ...keys.removed, ...keys.changed].includes(citation.key ?? "");
}

function ConfigEntry({ item, focused }: { item: ConfigItem; focused: boolean }) {
  const keys =
    item.kind === "env" && item.change === "changed" ? item.keys : null;
  const entry = useRef<HTMLLIElement>(null);
  useEffect(() => {
    if (focused) entry.current?.scrollIntoView?.();
  }, [focused]);
  return (
    <li
      ref={entry}
      className={focused ? "plan-config-item plan-config-item-focus" : "plan-config-item"}
      aria-current={focused ? "true" : undefined}
    >
      <span className="plan-config-head">
        <span className="plan-mono">{item.name}</span>
        <Tag data-change={item.change}>
          {item.change === "unknown" ? "Unknown" : item.change}
        </Tag>
      </span>
      {item.kind === "env" && item.branch && (
        <span className="plan-config-branch">
          <span className="plan-keys-label">Branch</span>
          <span className="plan-mono">{item.branch}</span>
          {item.commit && (
            <span className="plan-mono" title={item.commit}>
              {item.commit.slice(0, 7)}
            </span>
          )}
          {item.branch_chosen && <Tag>chosen</Tag>}
        </span>
      )}
      {keys && (
        <>
          <KeyList label="Added" keys={keys.added} />
          <KeyList label="Removed" keys={keys.removed} />
          <KeyList label="Changed" keys={keys.changed} />
          {keys.hidden ? (
            <Note>
              {keys.hidden} {keys.hidden === 1 ? "name" : "names"} not shown
              because they look like values
            </Note>
          ) : null}
        </>
      )}
      {item.not_restored && <Note tone="warning">{item.not_restored}</Note>}
    </li>
  );
}

function StepEntry({ step }: { step: PlanStep }) {
  const words = describeStep(step);
  return (
    <li className="plan-step">
      <span className="plan-step-head">
        <span className="plan-mono">{words.name}</span>
        <Tag>{words.use}</Tag>
      </span>
      <p className="plan-step-line">
        {words.headline}
        {words.emphasis && (
          <>
            {": "}
            <strong className="plan-step-emphasis">{words.emphasis}</strong>
          </>
        )}
      </p>
      {words.table && (
        <table aria-label="Weights">
          <thead>
            <tr>
              {words.table.columns.map((column) => (
                <th key={column} scope="col">
                  {column}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {words.table.rows.map((row) => (
              <tr key={row[0]}>
                {row.map((cell, index) => (
                  <td key={index}>{cell}</td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {words.details.map((detail) => (
        <p key={detail} className="plan-step-line plan-old">
          {detail}
        </p>
      ))}
      {words.unreadable && <Note tone="warning">{words.unreadable}</Note>}
    </li>
  );
}

function StepList({
  steps,
  title = "Steps",
}: {
  steps: PlanStep[];
  title?: string;
}) {
  return (
    <section className="plan-steps" aria-label={title}>
      <h4 className="plan-steps-title">{title}</h4>
      <ul className="plan-config">
        {steps.map((step) => (
          <StepEntry key={step.name} step={step} />
        ))}
      </ul>
    </section>
  );
}

/** The steps of a service's plan, those of the blocks that run after the run each in a section of their own. */
function ServiceSteps({ steps }: { steps: PlanStep[] }) {
  const ordinary = steps.filter((step) => phaseOf(step) === "run");
  return (
    <>
      {ordinary.length > 0 && <StepList steps={ordinary} />}
      {afterPhases.map((phase) => {
        const inPhase = steps.filter((step) => phaseOf(step) === phase);
        return inPhase.length > 0 ? (
          <StepList key={phase} steps={inPhase} title={phaseTitle[phase]} />
        ) : null;
      })}
    </>
  );
}

/** A service no step deploys a version to: its plan has no version and puts no task definition back (a site restore). */
function isVersionless(service: PlanService, restore: boolean) {
  return service.version === "" && (!restore || !service.target_task_definition);
}

function columnsFor(
  restore: boolean,
  steps: RunStep[],
  withTasks: boolean,
  focus: AssistantCitation | null,
): DataColumn<PlanService>[] {
  const tasksColumn: DataColumn<PlanService>[] = withTasks
    ? [
        {
          key: "tasks",
          header: "Tasks",
          render: (service) => (
            <ul className="plan-config">
              {taskNotes(service, steps).map((note) => (
                <li key={note}>{note}</li>
              ))}
            </ul>
          ),
        },
      ]
    : [];
  return [
    {
      key: "service",
      header: "Service",
      render: (service) => <span className="plan-mono">{service.name}</span>,
    },
    {
      key: "from",
      header: restore ? "Now" : "From",
      render: (service) =>
        isVersionless(service, restore) ? (
          <span className="plan-old">no version change</span>
        ) : !service.previous_version ? (
          <span className="plan-old">{service.ecs_service === "" ? "–" : "unknown"}</span>
        ) : service.previous_version === service.version ? (
          <span className="plan-old">unchanged</span>
        ) : (
          <span className="plan-old plan-mono">{service.previous_version}</span>
        ),
    },
    {
      key: "to",
      header: restore ? "Restored to" : "To",
      render: (service) => (
        <span className="plan-mono">
          {isVersionless(service, restore) ? "–" : service.version}
        </span>
      ),
    },
    {
      key: "task",
      header: "Task definition",
      render: (service) => (
        <span className="plan-mono">
          {service.previous_task_definition === "" &&
          !service.target_task_definition
            ? "–"
            : service.previous_task_definition}
          {service.target_task_definition && (
            <>
              {" "}
              {"→"} {service.target_task_definition}
            </>
          )}
        </span>
      ),
    },
    ...tasksColumn,
    {
      key: "config",
      header: "Config",
      render: (service) => (
        <>
          {service.config.length === 0 ? (
            <span className="plan-old">none</span>
          ) : (
            <ul className="plan-config">
              {service.config.map((item) => (
                <ConfigEntry
                  key={`${item.kind}/${item.name}`}
                  item={item}
                  focused={citesConfigKey(focus, service.name, item)}
                />
              ))}
            </ul>
          )}
          {service.steps && service.steps.length > 0 && (
            <ServiceSteps steps={service.steps} />
          )}
        </>
      ),
    },
  ];
}

export function PlanPanel({ run }: { run: RunDetail }) {
  const { data: plan, error, isPending, refetch } = useRunPlan(run.id);
  const { focus } = useAssistant();

  // A 404 means "not planned yet". When the run's state moves past resolving (a state event on an open page),
  // ask again, so the plan appears without a reload, also for a person who cannot start the run.
  // The ref holds the state the run was in when the plan was last asked for. It moves only when we ask again, so a
  // state event that arrives while the first request is in flight is still seen once that request answers 404.
  const stateAtLastAsk = useRef(run.state);
  const notPlanned = error?.status === 404;
  useEffect(() => {
    if (!notPlanned || stateAtLastAsk.current === run.state) return;
    if (run.state === "resolving") return;
    stateAtLastAsk.current = run.state;
    void refetch();
  }, [run.state, notPlanned, refetch]);

  if (isPending || notPlanned) {
    return (
      <Card>
        <h2 className="plan-title">Plan</h2>
        {isPending ? (
          <Loading />
        ) : isFinalRunState(run.state) ? (
          <p className="plan-old">This run has no plan.</p>
        ) : (
          <p className="plan-old">
            Loading plan. It appears once the run has been planned.
          </p>
        )}
      </Card>
    );
  }
  if (error || !plan) {
    return (
      <Card>
        <h2 className="plan-title">Plan</h2>
        <Note tone="error">The plan could not be loaded: {error?.message}</Note>
      </Card>
    );
  }

  const restore = run.kind === "restore" || plan.restore_of != null;
  const failed = failedChecks(plan);
  const fallbacks = fallbackItems(plan);
  const fallbackGroups = groupFallbacks(fallbacks);
  const unverified = plan.checks.filter(
    (check) => check.status === "not_verified",
  );
  const warnings = plan.checks.filter((check) => check.status === "warning");

  return (
    <Card className="plan-panel">
      {/* Outside the details: in a failed run the card is closed and this is the reason it failed. */}
      {failed.length > 0 && (
        <Note tone="error" className="plan-failed">
          <p>
            <strong>This run cannot start.</strong>{" "}
            {plural(failed.length, "check failed", "checks failed")}.
          </p>
          <CheckList checks={failed} />
        </Note>
      )}
      {/* Outside the details too, so a warning shows while the plan card is closed. Warnings never stop a run. */}
      {warnings.length > 0 && (
        <Note tone="warning" className="plan-warnings">
          <p>Warnings that do not stop the run:</p>
          <CheckList checks={warnings} />
        </Note>
      )}
      <RequiredRuns met={plan.requires_met} />
      <ChangeWindowNote status={plan.change_window} />
      <PlanSummaryCard runId={run.id} label={run.label} environment={run.environment} page="run" />
      <details open={OPEN_STATES.includes(run.state)}>
        <summary>
          <span className="plan-title">Plan</span>
          <span className="plan-summary">{summaryLine(plan)}</span>
        </summary>
        <div className="plan-body">
          {(run.foreign_changes ?? []).map((change) => (
            <Note tone="info" key={change.account}>
              This run also changes AWS account {change.account} (
              {change.steps.join(", ")}). Permission, approval and freezes
              follow its environments:{" "}
              {change.environments.map((env) => env.name).join(", ")}.
              {change.approval_reason ? ` It ${change.approval_reason}.` : ""}
            </Note>
          ))}
          {fallbackGroups.length > 0 && (
            <Note tone="warning">
              {fallbackGroups.map((group) => (
                <p key={`${group.branch}/${group.version}`}>
                  {fallbackSentence(group)}
                </p>
              ))}
            </Note>
          )}
          {unverified.length > 0 && (
            <Note tone="info">
              {plural(unverified.length, "check", "checks")} could not be
              verified:{" "}
              {unverified
                .map((check) => `${check.name} for ${check.service}`)
                .join(", ")}
              .
            </Note>
          )}
          {run.steps
            .filter((step) => (step.batches ?? 0) > 1)
            .map((step) => (
              <Note tone="info" key={step.id}>
                {batchPlanText(step, run.legs)}
              </Note>
            ))}
          <DataTable
            label="Plan"
            columns={columnsFor(
              restore,
              run.steps,
              plan.services.some(
                (service) => service.desired_count !== undefined,
              ),
              focus,
            )}
            rows={plan.services}
            rowKey={(service) => service.name}
            empty={<p className="plan-old">The plan changes no services.</p>}
            minWidth={640}
          />
          <ChildPlans children={plan.children ?? []} />
        </div>
      </details>
      {/* Outside the details, like the failed checks: in a finished run the card is closed and this explains what is missing. */}
    </Card>
  );
}

/** The plans of the jobs a run starts, under the run's own plan (approved together with it). */
function ChildPlans({ children }: { children: PlanChild[] }) {
  if (children.length === 0) return null;
  return (
    <div className="plan-children">
      {children.map((child) => (
        <div key={child.step} className="plan-child">
          {child.visible && child.plan ? (
            <>
              <p>
                <strong>{`Step ${child.step} starts job ${child.job}`}</strong>
                {child.plan.checks.some((check) => check.status === "failed")
                  ? ". Some of its checks failed."
                  : "."}
              </p>
              <ul>
                {child.plan.services.map((service) => (
                  <li key={service.name}>
                    <span className="mono">{service.name}</span>{" "}
                    <span className="mono">{service.version}</span>
                  </li>
                ))}
              </ul>
              <ChildPlans children={child.plan.children ?? []} />
            </>
          ) : (
            <p>{`Step ${child.step} starts a job you may not look into.`}</p>
          )}
        </div>
      ))}
    </div>
  );
}
