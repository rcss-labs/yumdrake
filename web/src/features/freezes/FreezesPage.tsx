import { useMemo, useState } from "react";
import { useSearchParams } from "react-router-dom";
import type { FormEvent } from "react";
import { errorMessage } from "../../api/client";
import type {
  AccountSummary,
  EnvironmentSummary,
  Freeze,
  JobSummary,
} from "../../api/types";
import { can, canSomewhere } from "../../auth/permissions";
import { useMe } from "../../auth/session";
import {
  Button,
  Card,
  Checkbox,
  ConfirmDialog,
  DataTable,
  EmptyState,
  ErrorState,
  Field,
  FilterBar,
  Loading,
  Note,
  PageHeader,
  Segmented,
  Select,
  TextInput,
  Time,
  useListView,
  usualOrder,
  usualSort,
} from "../../ui";
import type { DataColumn, ListField } from "../../ui";
import { useInventory } from "../admin/connectionsQueries";
import { useJobs } from "../jobs/queries";
import { useCreateFreeze, useLiftFreeze } from "./freezeActions";
import { useFreezes } from "../runs/queries";
import "./freezes.css";

const hourMs = 3_600_000;
const dayMs = 24 * hourMs;
const maxDays = 30;

const presets: Record<string, { label: string; ms: number }> = {
  "1h": { label: "1 hour", ms: hourMs },
  "4h": { label: "4 hours", ms: 4 * hourMs },
  "1d": { label: "1 day", ms: dayMs },
};

const accountText = (account: AccountSummary) =>
  `${account.aws_account} · ${account.name ?? "Not connected"}`;

/** The account each environment belongs to; an environment that left the inventory has none. */
function accountOfEnvironment(
  environments: EnvironmentSummary[],
  accounts: AccountSummary[],
  environment: string,
): AccountSummary | undefined {
  const accountId = environments.find(
    (candidate) => candidate.name === environment,
  )?.aws_account;
  return accounts.find((account) => account.aws_account === accountId);
}

function jobsText(freeze: Freeze, titles: Map<string, string>): string {
  if (freeze.jobs.length === 0) return "All jobs";
  return freeze.jobs.map((id) => titles.get(id) || id).join(", ");
}

function FreezeForm({
  accounts: chosenAccounts,
  initialEnvironment,
}: {
  /** The accounts chosen in the filter bar; none means every account. */
  accounts: string[];
  initialEnvironment: string;
}) {
  const me = useMe();
  const inventory = useInventory();
  const jobsQuery = useJobs();
  const create = useCreateFreeze();
  const [environment, setEnvironment] = useState("");
  const [scope, setScope] = useState<"all" | "specific">("all");
  const [chosenJobs, setChosenJobs] = useState<string[]>([]);
  const [reason, setReason] = useState("");
  const [length, setLength] = useState("4h");
  const [days, setDays] = useState("");
  const [errors, setErrors] = useState<{
    environment?: string;
    jobs?: string;
    reason?: string;
    days?: string;
    form?: string;
  }>({});

  const accounts = (inventory.data?.accounts ?? []).filter(
    (candidate) =>
      chosenAccounts.length === 0 ||
      chosenAccounts.includes(candidate.aws_account),
  );
  // Only environments the person may freeze are offered.
  const knownEnvironments = new Set(
    (inventory.data?.environments ?? [])
      .filter((candidate) =>
        can(me, "freeze", {
          label: candidate.label,
          environment: candidate.name,
        }),
      )
      .map((candidate) => candidate.name),
  );
  const allJobs = jobsQuery.data?.jobs ?? [];
  const jobsFor = (name: string): JobSummary[] => {
    const label = (inventory.data?.environments ?? []).find(
      (candidate) => candidate.name === name,
    )?.label;
    if (label === undefined) return [];
    return allJobs.filter(
      (job) => job.job_id !== "" && job.runnable && job.labels.includes(label),
    );
  };
  const jobs = jobsFor(environment);
  const folders = [...new Set(jobs.map((job) => job.folder))];

  function chooseEnvironment(name: string) {
    setEnvironment(name);
    const allowed = new Set(jobsFor(name).map((job) => job.job_id));
    setChosenJobs((current) => current.filter((jobId) => allowed.has(jobId)));
  }

  // A link such as ?environment=dev-01 opens the form with that environment chosen, once the inventory is known.
  // Only an environment the form offers under the chosen account is taken; each new address value is applied once.
  const [appliedFor, setAppliedFor] = useState<string | null>(null);
  if (inventory.data && appliedFor !== initialEnvironment) {
    setAppliedFor(initialEnvironment);
    const offered =
      initialEnvironment !== "" &&
      knownEnvironments.has(initialEnvironment) &&
      accounts.some((candidate) =>
        candidate.environments.includes(initialEnvironment),
      );
    if (offered) chooseEnvironment(initialEnvironment);
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    const found: typeof errors = {};
    if (environment === "") found.environment = "Choose an environment";
    if (scope === "specific" && chosenJobs.length === 0)
      found.jobs = "Choose at least one job";
    if (reason.trim() === "") found.reason = "Give a reason so others know why";
    let duration = presets[length]?.ms ?? 0;
    if (length === "custom") {
      const count = Number(days);
      if (!Number.isInteger(count) || count < 1 || count > maxDays) {
        found.days = `A freeze lasts between 1 and ${maxDays} days`;
      } else {
        // One minute under the limit, so a slow request or fast clock is not refused for 30 days exactly.
        duration = Math.min(count * dayMs, maxDays * dayMs - 60_000);
      }
    }
    setErrors(found);
    if (Object.keys(found).length > 0) return;
    try {
      await create.mutateAsync({
        environment,
        jobs: scope === "specific" ? chosenJobs : [],
        reason: reason.trim(),
        expires_at: new Date(Date.now() + duration).toISOString(),
      });
      setReason("");
      setDays("");
      setChosenJobs([]);
    } catch (failure) {
      setErrors({ form: errorMessage(failure) });
    }
  }

  const toggleJob = (jobId: string, on: boolean) =>
    setChosenJobs((current) =>
      on
        ? [...current, jobId]
        : current.filter((candidate) => candidate !== jobId),
    );

  return (
    <aside className="freezes-panel" aria-label="Freeze deployments">
      <Card>
        <form
          className="freezes-form"
          onSubmit={(event) => void submit(event)}
          noValidate
        >
          <h2>Freeze deployments</h2>
          <Field label="Environment" error={errors.environment}>
            <Select
              value={environment}
              onChange={(event) => chooseEnvironment(event.target.value)}
            >
              <option value="">Choose an environment</option>
              {accounts.map((candidate) => (
                <optgroup
                  key={candidate.aws_account}
                  label={accountText(candidate)}
                >
                  {candidate.environments
                    .filter((name) => knownEnvironments.has(name))
                    .map((name) => (
                      <option key={name} value={name}>
                        {name}
                      </option>
                    ))}
                </optgroup>
              ))}
            </Select>
          </Field>
          <div className="ui-field">
            <span className="ui-field-label">Jobs</span>
            <Segmented
              label="Which jobs"
              value={scope}
              onChange={(value) => setScope(value as "all" | "specific")}
              options={[
                { value: "all", label: "All jobs" },
                { value: "specific", label: "Specific jobs" },
              ]}
            />
            {errors.jobs && (
              <p className="ui-field-error" role="alert">
                {errors.jobs}
              </p>
            )}
          </div>
          {scope === "specific" && (
            <div className="freezes-jobs">
              {jobsQuery.isPending && <Loading />}
              {jobsQuery.error && (
                <ErrorState
                  error={jobsQuery.error}
                  onRetry={() => void jobsQuery.refetch()}
                />
              )}
              {environment === "" && (
                <p className="freezes-jobs-empty">
                  Choose an environment first
                </p>
              )}
              {environment !== "" &&
                !jobsQuery.isPending &&
                !jobsQuery.error &&
                jobs.length === 0 && (
                  <p className="freezes-jobs-empty">
                    No job can run in {environment}.
                  </p>
                )}
              {folders.map((folder) => (
                <fieldset key={folder} className="freezes-folder">
                  <legend>{folder || "No folder"}</legend>
                  {jobs
                    .filter((job: JobSummary) => job.folder === folder)
                    .map((job) => (
                      <Checkbox
                        key={job.job_id}
                        value={job.job_id}
                        checked={chosenJobs.includes(job.job_id)}
                        onChange={(event) =>
                          toggleJob(job.job_id, event.target.checked)
                        }
                        label={
                          <>
                            {job.title || job.job_id}{" "}
                            <span className="freezes-job-id">{job.job_id}</span>
                          </>
                        }
                      />
                    ))}
                </fieldset>
              ))}
            </div>
          )}
          {/* The kit has no Textarea; a single-line TextInput is enough for a one-sentence reason. */}
          <Field
            label="Reason"
            error={errors.reason}
            hint="Shown to everyone who tries to deploy while the freeze lasts."
          >
            <TextInput
              autoComplete="off"
              value={reason}
              onChange={(event) => setReason(event.target.value)}
            />
          </Field>
          <div className="freezes-length">
            <Field label="Length">
              <Select
                value={length}
                onChange={(event) => setLength(event.target.value)}
              >
                {Object.entries(presets).map(([value, preset]) => (
                  <option key={value} value={value}>
                    {preset.label}
                  </option>
                ))}
                <option value="custom">Custom</option>
              </Select>
            </Field>
            {length === "custom" && (
              <Field
                label="Days"
                error={errors.days}
                hint={`Up to ${maxDays} days.`}
              >
                <TextInput
                  inputMode="numeric"
                  autoComplete="off"
                  value={days}
                  onChange={(event) => setDays(event.target.value)}
                />
              </Field>
            )}
          </div>
          {errors.form && <Note tone="error">{errors.form}</Note>}
          <div className="freezes-actions">
            <Button type="submit" variant="primary" loading={create.isPending}>
              Freeze deployments
            </Button>
          </div>
        </form>
      </Card>
    </aside>
  );
}

export function FreezesPage() {
  const me = useMe();
  const canFreeze = canSomewhere(me, "freeze");
  const canLiftAny = canSomewhere(me, "lift_freeze");
  const freezes = useFreezes();
  const lift = useLiftFreeze();
  const inventory = useInventory();
  const jobsQuery = useJobs();
  const [params] = useSearchParams();
  const initialEnvironment = params.get("environment") ?? "";
  const [lifting, setLifting] = useState<Freeze | null>(null);
  const [failure, setFailure] = useState("");

  async function confirmLift() {
    const freeze = lifting;
    if (!freeze) return;
    setLifting(null);
    setFailure("");
    try {
      await lift.mutateAsync({ id: freeze.id });
    } catch (error) {
      setFailure(errorMessage(error));
    }
  }

  const accounts = inventory.data?.accounts ?? [];
  const environments = inventory.data?.environments ?? [];
  const titles = new Map(
    (jobsQuery.data?.jobs ?? []).map((job) => [job.job_id, job.title]),
  );
  const accountOf = (freeze: Freeze) =>
    accountOfEnvironment(environments, accounts, freeze.environment);
  const everyFreeze = useMemo(
    () => [...(freezes.data?.active ?? []), ...(freezes.data?.ended ?? [])],
    [freezes.data],
  );
  // The filter keys avoid "environment": that address parameter opens the form with an environment chosen.
  const fields: ListField<Freeze>[] = [
    usualOrder(everyFreeze),
    {
      key: "env",
      label: "Environment",
      values: (freeze) => freeze.environment,
      sort: (freeze) => freeze.environment,
    },
    {
      key: "account",
      label: "Account",
      empty: "Unknown",
      values: (freeze) =>
        accountOfEnvironment(environments, accounts, freeze.environment)
          ?.aws_account,
      options: [
        ...accounts.map((candidate) => ({
          value: candidate.aws_account,
          label: accountText(candidate),
        })),
        ...(everyFreeze.some(
          (freeze) =>
            !accountOfEnvironment(environments, accounts, freeze.environment),
        )
          ? [{ value: "", label: "Unknown" }]
          : []),
      ],
    },
    {
      key: "jobs",
      label: "Jobs",
      values: (freeze) => freeze.jobs,
      valueLabel: (id) => titles.get(id) || id,
      empty: "All jobs",
      // A freeze on every job blocks the chosen one as well.
      always: (freeze) => freeze.jobs.length === 0,
      sort: (freeze) => jobsText(freeze, titles),
    },
    {
      key: "by",
      label: "Made by",
      values: (freeze) => freeze.created_by_name,
      sort: (freeze) => freeze.created_by_name,
    },
    {
      key: "started",
      label: "Started",
      kind: "time",
      sort: (freeze) => Date.parse(freeze.created_at),
    },
    {
      key: "until",
      label: "Until",
      kind: "due",
      sort: (freeze) => Date.parse(freeze.ended_at ?? freeze.expires_at),
    },
  ];
  const list = useListView({
    fields,
    defaultSort: usualSort,
    text: (freeze) => `${freeze.reason} ${jobsText(freeze, titles)}`,
  });
  // The form offers real accounts only; "Unknown" (an empty value) names no account to narrow it by.
  const chosenAccounts = (list.view.filters.account ?? []).filter((account) => account !== "");
  const onlyAccountChosen =
    list.view.q === "" &&
    Object.keys(list.view.filters).every((key) => key === "account");

  // An environment that left the inventory has no label: only an unlabelled grant matches it.
  const mayLift = (freeze: Freeze) =>
    can(me, "lift_freeze", {
      label: environments.find(
        (candidate) => candidate.name === freeze.environment,
      )?.label,
      environment: freeze.environment,
    });
  const liftColumn: DataColumn<Freeze> = {
    key: "lift",
    header: "Lift",
    render: (freeze) =>
      mayLift(freeze) ? (
        <Button
          size="sm"
          aria-label={`Lift ${freeze.environment}`}
          onClick={() => setLifting(freeze)}
        >
          Lift
        </Button>
      ) : null,
  };
  const environmentColumn: DataColumn<Freeze> = {
    key: "environment",
    sortKey: "env",
    header: "Environment",
    render: (freeze) => {
      const found = accountOf(freeze);
      return (
        <>
          <span className="freezes-name">{freeze.environment}</span>{" "}
          <span className="freezes-account">
            {found ? accountText(found) : "Unknown"}
          </span>
        </>
      );
    },
  };
  const jobsColumn: DataColumn<Freeze> = {
    key: "jobs",
    sortKey: "jobs",
    header: "Jobs",
    render: (freeze) => jobsText(freeze, titles),
  };
  const reasonColumn: DataColumn<Freeze> = {
    key: "reason",
    header: "Reason",
    render: (freeze) => freeze.reason,
  };
  const activeColumns: DataColumn<Freeze>[] = [
    environmentColumn,
    jobsColumn,
    reasonColumn,
    { key: "who", sortKey: "by", header: "By", render: (freeze) => freeze.created_by_name },
    {
      key: "until",
      sortKey: "until",
      header: "Until",
      render: (freeze) => <Time iso={freeze.expires_at} />,
    },
    ...(canLiftAny ? [liftColumn] : []),
  ];
  const endedColumns: DataColumn<Freeze>[] = [
    environmentColumn,
    jobsColumn,
    reasonColumn,
    {
      key: "ended",
      sortKey: "until",
      header: "Ended",
      render: (freeze) => (
        <>
          {freeze.ended_by_name
            ? `lifted by ${freeze.ended_by_name}`
            : "expired"}{" "}
          · <Time iso={freeze.ended_at ?? freeze.expires_at} />
        </>
      ),
    },
  ];

  const activeRows = list.apply(freezes.data?.active ?? []);
  const endedRows = list.apply(freezes.data?.ended ?? []);
  const emptyText =
    onlyAccountChosen && chosenAccounts.length > 0
      ? "Deployments are open in this account."
      : list.filtered
        ? "No freeze matches the filters."
        : "Deployments are open everywhere.";

  return (
    <>
      <PageHeader
        title="Freezes"
        lead="While a freeze lasts, no deployment of its jobs can start in its environment. Runs already going are not stopped."
      />
      {failure && <Note tone="error">{failure}</Note>}
      {freezes.isPending && <Loading />}
      {freezes.error && (
        <ErrorState
          error={freezes.error}
          onRetry={() => void freezes.refetch()}
        />
      )}
      {freezes.data && (
        <FilterBar
          list={list}
          rows={everyFreeze}
          shown={activeRows.length + endedRows.length}
          noun={["freeze", "freezes"]}
          searchLabel="Search freezes"
        />
      )}
      {freezes.data && (
        <div
          className={
            canFreeze
              ? "freezes-layout freezes-layout-managed"
              : "freezes-layout"
          }
        >
          <section className="freezes-active">
            <Card flush>
              <h2 className="freezes-title">Active · {activeRows.length}</h2>
              <DataTable
                label="Active freezes"
                columns={activeColumns}
                sorting={list.sorting}
                rows={activeRows}
                rowKey={(freeze) => freeze.id}
                minWidth={640}
                empty={
                  <EmptyState
                    className="freezes-empty"
                    title="No active freezes"
                  >
                    {emptyText}
                  </EmptyState>
                }
              />
            </Card>
          </section>
          {canFreeze && (
            <FreezeForm
              accounts={chosenAccounts}
              initialEnvironment={initialEnvironment}
            />
          )}
          <section className="freezes-ended">
            <Card flush>
              <h2 className="freezes-title">Recently ended</h2>
              <DataTable
                label="Ended freezes"
                columns={endedColumns}
                sorting={list.sorting}
                rows={endedRows}
                rowKey={(freeze) => freeze.id}
                minWidth={560}
                empty={
                  <EmptyState
                    className="freezes-empty"
                    title="No ended freezes"
                  >
                    {list.filtered
                      ? "No freeze matches the filters."
                      : "Freezes appear here after they expire or are lifted."}
                  </EmptyState>
                }
              />
            </Card>
          </section>
        </div>
      )}
      <ConfirmDialog
        open={lifting !== null}
        title={`Lift the freeze on ${lifting?.environment ?? ""}?`}
        body="Deployments there can start again at once. Nothing already stopped is resumed."
        confirmLabel="Lift freeze"
        onConfirm={() => void confirmLift()}
        onCancel={() => setLifting(null)}
      />
    </>
  );
}
