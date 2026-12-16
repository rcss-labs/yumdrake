import { useState } from 'react'
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api, errorMessage } from '../../api/client'
import { ApiError } from '../../api/error'
import { useCan } from '../../api/hooks'
import type { CreateRunRequest, EnvironmentSummary, JobDetail, JobGroup, JobVersions, RunDetail, Selection } from '../../api/types'
import { Button, Card, ConfirmDialog, ErrorState, Loading, Note, ProblemList } from '../../ui'
import { CARD_HEADER } from '../assistant/cardModel'
import { FreezeBanner } from '../freezes/FreezeBanner'
import { useInventory } from '../inventory/queries'
import { runsKey, useJobConfigBranches, useJobVersions } from '../runs/queries'
import { RunRefText } from '../runs/RunRefText'
import { InputsEditor } from './InputsEditor'
import { answersOf, defaultValues, inputProblems, missingRequired, valuesFromStored, type InputValues } from './inputsModel'
import { choicesFromPrefill, readRunPrefill, type RunPrefill } from './runPrefill'
import { SelectionEditor } from './SelectionEditor'
import { buildSelection, emptyChoices, plural, type Choices, type ScheduleDraft } from './runSelection'
import './run-tab.css'

/** A selected service whose chosen version a requires entry refuses, with the reason. */
interface Refusal {
  key: string
  service: string
  version: string
  reason: string
}

/** The refused services of a selection: each service's effective version is checked against its own requires verdict. */
function refusalsOf(groups: JobGroup[], data: JobVersions, selection: Selection): Refusal[] {
  const refusals: Refusal[] = []
  for (const group of groups) {
    for (const [service, version] of Object.entries(selection[group.id]?.services ?? {})) {
      if (version === '') continue
      const verdict = data.groups[group.id]?.services[service]?.find((item) => item.tag === version)?.requires
      if (verdict && !verdict.ok) refusals.push({ key: `${group.id}/${service}`, service, version, reason: verdict.reason })
    }
  }
  return refusals
}

/** POST /api/v1/jobs/{id}/runs as useCreateRun does, plus the assistant card header when a proposed run is started from its card. */
function useStartRun(jobId: string, assistantCard: string | null) {
  const queryClient = useQueryClient()
  return useMutation<RunDetail, ApiError, CreateRunRequest>({
    mutationFn: (request) =>
      api<RunDetail>(
        'POST',
        `/api/v1/jobs/${encodeURIComponent(jobId)}/runs`,
        request,
        assistantCard === null ? undefined : { headers: { [CARD_HEADER]: assistantCard } },
      ),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: runsKey }),
  })
}

interface RunFormProps {
  job: JobDetail
  groups: JobGroup[]
  environment: EnvironmentSummary
  environments: EnvironmentSummary[]
  onEnvironment(name: string): void
  assistantCard: string | null
  /** What the command palette filled the form in with, read once when the form first appears. */
  prefill: RunPrefill | null
}

function RunForm({ job, groups, environment, environments, onEnvironment, assistantCard, prefill }: RunFormProps) {
  const canDo = useCan()
  const navigate = useNavigate()
  // Choices outlive a change of environment, and the previous environment's lists stay on screen until the
  // new ones arrive; a choice the new environment does not have falls back to the default.
  const versionsQuery = useJobVersions(job.job_id, environment.name, { keepPrevious: true })
  // The branch list only offers suggestions: while it loads, or if it fails, the branch simply follows the version,
  // and a branch that is already chosen stays on screen so it can be seen and cleared.
  const configBranches = useJobConfigBranches(job.job_id, environment.name, { keepPrevious: true })
  const create = useStartRun(job.job_id, assistantCard)
  const inputs = job.definition?.inputs ?? []
  const [choices, setChoices] = useState<Choices>(() => (prefill ? choicesFromPrefill(groups, prefill) : emptyChoices))
  const [confirming, setConfirming] = useState(false)
  const [values, setValues] = useState<InputValues>(() => (prefill ? valuesFromStored(inputs, prefill.inputs) : defaultValues(inputs)))

  const allowed = canDo('run', { label: environment.label, environment: environment.name, folderId: job.folder_id })
  const canSchedule = canDo('manage_schedules', { label: environment.label, environment: environment.name, folderId: job.folder_id })
  const approvalNeeded = (job.definition?.approval?.labels ?? []).includes(environment.label)
  // The notes describe the versions of this environment, so the previous environment's notes are not shown while the new ones load.
  const requiresNotes = versionsQuery.isSuccess && !versionsQuery.isPlaceholderData ? (versionsQuery.data.requires_notes ?? []) : []

  // Any change to the choices clears the last answer of the server, which was about the old choices.
  const change = (update: (current: Choices) => Choices) => {
    create.reset()
    setChoices(update)
  }

  const failedProblems = create.error?.problems ?? []
  const sorted = inputProblems(inputs, failedProblems)
  const missing = missingRequired(inputs, values)

  // The versions the prefill names that this environment does not offer; known only once the versions have loaded.
  const loadedVersions = versionsQuery.isSuccess && !versionsQuery.isPlaceholderData ? versionsQuery.data : undefined
  const notOffered = (prefill && loadedVersions
    ? prefill.selection.filter((entry) => {
        const group = groups.find((candidate) => candidate.id === entry.group)
        return group !== undefined && entry.version !== '' && !(loadedVersions.groups[group.id]?.common ?? []).includes(entry.version)
      })
    : []
  ).map((entry) => ({ label: groups.find((candidate) => candidate.id === entry.group)?.label ?? entry.group, version: entry.version }))

  const banner = prefill && (
    <>
      <Note>{`Filled in from "${prefill.text}". Check everything, then press Run.`}</Note>
      {prefill.unresolved.length > 0 && (
        <Note tone="warning">
          <p>Not filled in:</p>
          <ul>
            {prefill.unresolved.map((item, index) => (
              // The list never reorders, and the same field and value can be reported twice.
              <li key={index}>{`${item.field}: ${item.value} — ${item.reason}`}</li>
            ))}
          </ul>
        </Note>
      )}
      {notOffered.map((item) => (
        <Note key={`${item.label}/${item.version}`} tone="warning">{`Version ${item.version} of ${item.label} is not available in ${environment.name}.`}</Note>
      ))}
    </>
  )

  const editor = (
    <>
      {banner}
      <SelectionEditor
        groups={groups}
        environment={environment}
        environments={environments}
        onEnvironment={(name) => {
          create.reset()
          onEnvironment(name)
        }}
        versionsQuery={versionsQuery}
        configBranches={configBranches.data}
        choices={choices}
        onChange={change}
        allowed={allowed}
        beforeGroups={
          <>
            <InputsEditor
              inputs={inputs}
              title={job.definition?.inputs_title}
              values={values}
              problems={sorted.byInput}
              disabled={!allowed}
              onChange={(next) => {
                create.reset()
                setValues(next)
              }}
            />
            {requiresNotes.map((sentence) => (
              <Note key={sentence}>{sentence}</Note>
            ))}
          </>
        }
      />
    </>
  )

  if (!versionsQuery.isSuccess) {
    return (
      <div className="run-layout">
        <div className="run-main">{editor}</div>
      </div>
    )
  }

  const data = versionsQuery.data
  const { selection, lines, missingVersion, unchosen } = buildSelection(groups, data, choices)
  const noCommonVersion = missingVersion && lines.some((line) => line.group.needs_version && line.version === '' && !unchosen.includes(line.group))
  const total = lines.reduce((sum, line) => sum + line.count, 0)
  const canPlan = allowed && total > 0 && !missingVersion && missing.length === 0 && !create.isPending && !versionsQuery.isPlaceholderData
  const refusals = refusalsOf(groups, data, selection)
  const canRun = canPlan && refusals.length === 0

  // The run starts as soon as its plan is ready, so a label that needs approval is confirmed here, before it is created.
  const run = () => {
    setConfirming(false)
    const request: CreateRunRequest = { environment: environment.name, selection, start: true }
    if (inputs.length > 0) request.inputs = answersOf(inputs, values)
    create.mutate(request, { onSuccess: (created) => navigate(`/runs/${created.id}`) })
  }

  const failure = create.error
  const problems = sorted.rest

  return (
    <div className="run-layout">
      <div className="run-main">{editor}</div>

      <Card className="run-card run-summary">
        <h2>{`Plan for ${environment.name}`}</h2>
        <FreezeBanner environment={environment.name} job={job.job_id} />
        {total === 0 ? (
          <p className="job-sub">Nothing is selected yet</p>
        ) : (
          <>
            <p>{`${total} ${plural(total)} selected`}</p>
            <ol className="run-plan-list">
              {lines.map((line) => (
                <li key={line.group.id}>
                  {line.group.needs_version
                    ? `${line.group.label}: ${line.count} ${plural(line.count)} ${line.version ? `at ${line.version}` : 'no version chosen'}`
                    : `${line.group.label}: ${line.count} ${plural(line.count)}`}
                  {line.configBranch !== '' && <span className="run-override">{`config branch ${line.configBranch}`}</span>}
                  {line.overrides.map(([service, tag]) => (
                    <span key={service} className="run-override">{`${service} at ${tag}`}</span>
                  ))}
                </li>
              ))}
            </ol>
          </>
        )}
        {unchosen.length > 0 && (
          <Note tone="warning">{`Choose a version for ${unchosen.map((group) => group.label).join(', ')} to plan the run.`}</Note>
        )}
        {noCommonVersion && <Note tone="warning">A selected group has no version that all its services share, so it cannot be planned.</Note>}
        {approvalNeeded && (
          <Note tone="warning">
            This job needs approval in {environment.label}. The run starts planning at once, then waits until someone approves it.
          </Note>
        )}
        {missing.length > 0 && <Note tone="warning">{`Answer ${missing.join(', ')} before running.`}</Note>}
        {failure &&
          (failedProblems.length === 0 ? (
            <Note tone="error">{errorMessage(failure)}</Note>
          ) : problems.length > 0 ? (
            <Note tone="error">
              <p>The selection cannot be planned.</p>
              <ProblemList problems={problems} />
            </Note>
          ) : (
            <Note tone="error">The inputs cannot be used. See the problems above.</Note>
          ))}
        {allowed && (
          <Button variant="primary" disabled={!canRun} loading={create.isPending} onClick={approvalNeeded ? () => setConfirming(true) : run}>
            Run
          </Button>
        )}
        {allowed &&
          refusals.map((refusal) => (
            <p key={refusal.key} className="run-refusal">
              <RunRefText text={`${refusal.service} ${refusal.version}: ${refusal.reason}`} />
            </p>
          ))}
        {allowed && canSchedule && (
          <Button
            disabled={!canPlan}
            onClick={() => navigate('/schedules/new', { state: { job: job.job_id, environment: environment.name, choices, inputs: values } satisfies ScheduleDraft })}
          >
            Schedule…
          </Button>
        )}
        <ConfirmDialog
          open={confirming}
          title={`Run in ${environment.name}?`}
          body={`This job needs approval in ${environment.label}. The run will wait for approval before anything is deployed.`}
          confirmLabel="Run and wait for approval"
          onConfirm={run}
          onCancel={() => setConfirming(false)}
        />
      </Card>
    </div>
  )
}

export function RunTab({ job }: { job: JobDetail }) {
  const [searchParams, setSearchParams] = useSearchParams()
  const location = useLocation()
  const inventory = useInventory()
  const definition = job.definition
  // The last fill from the palette and the navigation that brought it. It outlives the navigations that follow (a
  // change of environment drops the location state), and a new fill gives the form a new key, so it starts again.
  const arrived = readRunPrefill(location.state)
  const [filled, setFilled] = useState<{ key: string; prefill: RunPrefill } | null>(() =>
    arrived ? { key: location.key, prefill: arrived } : null,
  )
  if (arrived && filled?.key !== location.key) setFilled({ key: location.key, prefill: arrived })

  if (!job.runnable || !definition) {
    return (
      <Note tone="error">
        This job cannot be run. {job.sync_error || 'No good version of the file has been read yet.'}
      </Note>
    )
  }
  if (inventory.isPending) return <Loading />
  if (inventory.isError) return <ErrorState error={inventory.error} onRetry={() => void inventory.refetch()} />

  const labels = definition.labels ?? []
  const environments = inventory.data.environments.filter((environment) => labels.includes(environment.label))
  const requested = searchParams.get('env')
  const assistantCard = searchParams.get('assistant_card')
  const environment = environments.find((candidate) => candidate.name === requested) ?? environments[0]
  if (!environment) {
    return <Note>No environment in the inventory has a label this job permits.</Note>
  }

  const chooseEnvironment = (name: string) =>
    setSearchParams(
      (current) => {
        const next = new URLSearchParams(current)
        // The card proposed one environment; a run elsewhere is the person's own, not the assistant's.
        if (current.get('env') !== name) next.delete('assistant_card')
        next.set('tab', 'run')
        next.set('env', name)
        return next
      },
      { replace: true },
    )

  return (
    <RunForm
      key={filled?.key ?? 'form'}
      job={job}
      groups={definition.groups ?? []}
      environment={environment}
      environments={environments}
      onEnvironment={chooseEnvironment}
      assistantCard={assistantCard}
      prefill={filled?.prefill ?? null}
    />
  )
}
