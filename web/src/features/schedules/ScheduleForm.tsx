import { useState } from 'react'
import type { FormEvent } from 'react'
import { Link, useLocation, useNavigate, useParams } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import { ApiError } from '../../api/error'
import type { Problem, SaveScheduleRequest, ScheduleDetail, WeekStart } from '../../api/types'
import { useCan } from '../../api/hooks'
import { Button, Card, ErrorState, Field, Loading, Note, PageHeader, Segmented, Select, TextInput } from '../../ui'
import { useInventory } from '../inventory/queries'
import { useJob } from '../jobs/jobQueries'
import { useJobs } from '../jobs/queries'
import { SelectionEditor } from '../jobs/SelectionEditor'
import { InputsEditor } from '../jobs/InputsEditor'
import { answersOf, defaultValues, inputProblems, missingRequired, valuesFromStored, type InputValues } from '../jobs/inputsModel'
import { buildSelection, choicesFromSelection, emptyChoices, type Choices, type ScheduleDraft } from '../jobs/runSelection'
import { useJobConfigBranches, useJobVersions } from '../runs/queries'
import { useSaveSchedule, useSchedule } from './queries'
import { absoluteTime, browserTimeZone, dayFull, dayShort, daysText, onceDateText, relativeIn, timeZones, upcomingRuns, weekOrder, zonedInstant, zonedParts } from './scheduleTime'
import { useGeneralSettings } from '../settings/queries'
import { useNow } from './useNow'
import './schedules.css'

const NEEDS_APPROVAL = 'Needs approval, so it cannot be scheduled'
const everyDay = [0, 1, 2, 3, 4, 5, 6]
/** The quick picks: the working week for the instance's first day of the week (the numbers are the server's, 0 = Sunday), every day, and none. */
const presetsFor = (weekStart: WeekStart): [string, number[]][] => [
  weekStart === 'monday' ? ['Mon–Fri', [1, 2, 3, 4, 5]] : ['Sun–Thu', [0, 1, 2, 3, 4]],
  ['Every day', everyDay],
  ['Clear', []],
]

interface FormProps {
  existing?: ScheduleDetail
  draft?: ScheduleDraft
}

function ScheduleForm({ existing, draft }: FormProps) {
  const navigate = useNavigate()
  const now = useNow()
  const canDo = useCan()
  const jobs = useJobs()
  const inventory = useInventory()
  const save = useSaveSchedule(existing?.id)

  const [name, setName] = useState(existing?.name ?? '')
  const [jobId, setJobId] = useState(existing?.job_id ?? draft?.job ?? '')
  const [environmentName, setEnvironmentName] = useState(existing?.environment ?? draft?.environment ?? '')
  const [choices, setChoices] = useState<Choices | null>(draft?.choices ?? null)
  const [pickedValues, setPickedValues] = useState<InputValues | null>(draft?.inputs ?? null)
  const [kind, setKind] = useState<'once' | 'weekly'>(existing?.kind ?? 'weekly')
  const general = useGeneralSettings()
  const weekStart = general.data?.week_start ?? 'sunday'
  // A new schedule follows the instance's default zone until the person picks one; the browser's only stands in while it loads or fails.
  const [pickedZone, setPickedZone] = useState<string | null>(null)
  // A new schedule starts on the work week that matches the first day of the week, until the person picks days; an edit keeps its own.
  const [pickedDays, setDays] = useState<number[] | null>(null)
  const days = pickedDays ?? existing?.weekdays ?? presetsFor(weekStart)[0]![1]
  const timezone = pickedZone ?? existing?.timezone ?? general.data?.default_timezone ?? browserTimeZone()
  const onceParts = existing?.once_at ? zonedParts(existing.once_at, existing.timezone) : { date: '', time: '09:00' }
  const [date, setDate] = useState(onceParts.date)
  const [time, setTime] = useState(existing?.kind === 'weekly' ? existing.time : onceParts.time)
  const [problem, setProblem] = useState('')
  const [saveProblems, setSaveProblems] = useState<Problem[]>([])

  const job = useJob(jobId, jobId !== '')
  const labels = job.data?.definition?.labels ?? []
  const groups = job.data?.definition?.groups ?? []
  const jobInputs = job.data?.definition?.inputs ?? []
  const inputValues = pickedValues ?? (existing ? valuesFromStored(jobInputs, existing.inputs ?? {}) : defaultValues(jobInputs))
  const approvalLabels = job.data?.definition?.approval?.labels ?? []
  const environments = (inventory.data?.environments ?? []).filter((candidate) => labels.includes(candidate.label))
  const disabledEnvironments = Object.fromEntries(
    environments.filter((candidate) => approvalLabels.includes(candidate.label)).map((candidate) => [candidate.name, NEEDS_APPROVAL]),
  )
  const environment = environments.find((candidate) => candidate.name === environmentName) ?? environments.find((candidate) => !(candidate.name in disabledEnvironments)) ?? environments[0]
  const versions = useJobVersions(jobId, environment?.name ?? '', { keepPrevious: true })
  const configBranches = useJobConfigBranches(jobId, environment?.name ?? '', { keepPrevious: true })
  // Choices of a saved schedule are read once the job's groups are known; until the person changes any, they follow it.
  const effectiveChoices = choices ?? (existing && groups.length > 0 ? choicesFromSelection(groups, existing.selection) : emptyChoices)

  const target = job.data && environment ? { label: environment.label, environment: environment.name, folderId: job.data.folder_id } : undefined
  const allowed = target === undefined ? true : canDo('manage_schedules', target) && canDo('run', target)

  const toggleDay = (day: number) => setDays(days.includes(day) ? days.filter((candidate) => candidate !== day) : [...days, day])

  // What the summary says: the groups chosen (once their versions are known), the timing and the first runs.
  const chosenGroups = versions.isSuccess ? Object.keys(buildSelection(groups, versions.data, effectiveChoices).selection).map((id) => groups.find((group) => group.id === id)?.label ?? id) : []
  const onceInstant = kind === 'once' ? zonedInstant(date, time, timezone) : ''
  const timing = { kind, weekdays: days, time, onceAt: onceInstant === '' ? null : onceInstant, timezone }
  const firstRuns = upcomingRuns(timing, now, 3)
  const timingText =
    kind === 'weekly'
      ? days.length > 0
        ? `${daysText(days, weekStart).replace('Every day', 'every day')} at ${time}`
        : 'on no days yet'
      : onceInstant === ''
        ? 'once, on a day not chosen yet'
        : `once on ${onceDateText(onceInstant, timezone)} at ${time}`
  const jobTitle = job.data ? (jobs.data?.jobs.find((candidate) => candidate.job_id === jobId)?.title || jobId) : ''
  const sentence = job.data && environment ? `Deploy ${chosenGroups.length > 0 ? chosenGroups.join(', ') : 'nothing yet'} from ${jobTitle} to ${environment.name}, ${timingText} (${timezone}).` : 'Choose a job to see what will run.'

  async function submit(event: FormEvent) {
    event.preventDefault()
    setProblem('')
    if (name.trim() === '') return setProblem('Give the schedule a name')
    if (!job.data || !environment) return setProblem('Choose a job')
    if (!versions.isSuccess) return setProblem('Wait for the versions to load')
    const { selection, missingVersion } = buildSelection(groups, versions.data, effectiveChoices)
    const missing = missingRequired(jobInputs, inputValues)
    if (missing.length > 0) return setProblem(`Answer ${missing.join(', ')}`)
    if (Object.keys(selection).length === 0 || missingVersion) return setProblem('Choose at least one service, with a version')
    const request: SaveScheduleRequest = { name: name.trim(), job: job.data.job_id, environment: environment.name, selection, kind, timezone }
    if (jobInputs.length > 0) request.inputs = answersOf(jobInputs, inputValues)
    if (kind === 'weekly') {
      if (days.length === 0) return setProblem('Choose at least one weekday')
      request.weekdays = [...days].sort((a, b) => a - b)
      request.time = time
    } else {
      const instant = zonedInstant(date, time, timezone)
      if (instant === '') return setProblem('Choose a date and a time')
      request.once_at = instant
    }
    try {
      const saved = await save.mutateAsync(request)
      navigate(`/schedules/${saved.id}`)
    } catch (error) {
      setSaveProblems(error instanceof ApiError ? error.problems : [])
      setProblem(errorMessage(error))
    }
  }

  const eligibleJobs = (jobs.data?.jobs ?? []).filter((candidate) => candidate.runnable && candidate.job_id !== '')

  const title = existing ? `Edit ${existing.name}` : 'New schedule'

  return (
    <>
      <PageHeader
        crumbs={
          <>
            <Link to="/schedules">Schedules</Link>
            <span aria-hidden="true">/</span>
            <span>{title}</span>
          </>
        }
        title={title}
      />
      <form onSubmit={(event) => void submit(event)} noValidate>
        <div className="schedules-form-cols">
          <div className="schedules-steps">
            <Card>
              <div className="schedules-step-head">
                <span className="schedules-step-number" aria-hidden="true">
                  1
                </span>
                <h2>What to run</h2>
              </div>
              <div className="schedules-pair">
                <Field label="Name">
                  <TextInput autoComplete="off" placeholder="e.g. Nightly deploy to hetzner-02" value={name} onChange={(event) => setName(event.target.value)} />
                </Field>
                <Field label="Job">
                  <Select
                    value={jobId}
                    disabled={existing !== undefined}
                    onChange={(event) => {
                      setJobId(event.target.value)
                      setEnvironmentName('')
                      setChoices(null)
                      setPickedValues(null)
                    }}
                  >
                    <option value="">Choose a job</option>
                    {eligibleJobs.map((candidate) => (
                      <option key={candidate.job_id} value={candidate.job_id}>
                        {candidate.title || candidate.job_id}
                      </option>
                    ))}
                  </Select>
                </Field>
              </div>
            </Card>
            {jobId !== '' && job.isPending && <Loading />}
            {jobId !== '' && job.isError && <ErrorState error={job.error} onRetry={() => void job.refetch()} />}
            {job.data && environment && (
              <SelectionEditor
                groups={groups}
                environment={environment}
                environments={environments}
                disabledEnvironments={disabledEnvironments}
                onEnvironment={(next) => {
                  setEnvironmentName(next)
                }}
                versionsQuery={versions}
                configBranches={configBranches.data}
                choices={effectiveChoices}
                onChange={(update) => setChoices((current) => update(current ?? effectiveChoices))}
                allowed={allowed}
                notAllowedNote={<Note>You may not schedule runs in {environment.label}.</Note>}
                beforeGroups={
                  <InputsEditor
                    inputs={jobInputs}
                    title={job.data.definition?.inputs_title}
                    values={inputValues}
                    problems={inputProblems(jobInputs, saveProblems).byInput}
                    onChange={(next) => setPickedValues(next)}
                  />
                }
              />
            )}
            <Card>
              <div className="schedules-step-head">
                <span className="schedules-step-number" aria-hidden="true">
                  2
                </span>
                <h2>When</h2>
              </div>
              <Segmented
                label="How often"
                value={kind}
                onChange={(value) => setKind(value as 'once' | 'weekly')}
                options={[
                  { value: 'weekly', label: 'Every week' },
                  { value: 'once', label: 'Once' },
                ]}
              />
              {kind === 'weekly' && (
                <>
                  <div className="schedules-days-head">
                    <span>On these days</span>
                    <span className="schedules-presets">
                      {presetsFor(weekStart).map(([label, chosen]) => (
                        <button key={label} type="button" className="schedules-preset" onClick={() => setDays(chosen)}>
                          {label}
                        </button>
                      ))}
                    </span>
                  </div>
                  <div className="schedules-days" role="group" aria-label="Days">
                    {weekOrder(weekStart).map((day) => (
                      <button key={day} type="button" className="schedules-day" aria-pressed={days.includes(day)} aria-label={dayFull[day]} onClick={() => toggleDay(day)}>
                        {dayShort[day]}
                      </button>
                    ))}
                  </div>
                  {days.length === 0 && <p className="schedules-field-error">Pick at least one day.</p>}
                </>
              )}
              <div className="schedules-when">
                {kind === 'once' && (
                  <Field label="Date">
                    <TextInput type="date" value={date} onChange={(event) => setDate(event.target.value)} />
                  </Field>
                )}
                <Field label="Time">
                  <TextInput type="time" value={time} onChange={(event) => setTime(event.target.value)} />
                </Field>
                <Field label="Time zone">
                  <Select value={timezone} onChange={(event) => setPickedZone(event.target.value)}>
                    {timeZones(browserTimeZone(), [timezone]).map((candidate) => (
                      <option key={candidate} value={candidate}>
                        {candidate}
                      </option>
                    ))}
                  </Select>
                </Field>
              </div>
            </Card>
          </div>
          <aside className="ui-card schedules-summary" aria-label="Summary">
            <h2>Summary</h2>
            <p className="schedules-summary-sentence">{sentence}</p>
            <div>
              <h3>First runs</h3>
              {firstRuns.length > 0 ? (
                <ol className="schedules-times" aria-label="First runs">
                  {firstRuns.map((iso) => (
                    <li key={iso}>
                      <span>{absoluteTime(iso, timezone)}</span>
                      <span>{relativeIn(iso, now, timezone)}</span>
                    </li>
                  ))}
                </ol>
              ) : (
                <div className="schedules-none">Pick a day to see when it runs.</div>
              )}
            </div>
            <div className="schedules-runas-note">Runs as you. If you lose permission to run this job, it pauses itself.</div>
            {existing && <div className="schedules-runas-note">Saving makes you the owner of this schedule.</div>}
            {problem && (
              <p className="schedules-problem" role="alert">
                {problem}
              </p>
            )}
            <div className="schedules-form-actions">
              <Button type="submit" variant="primary" loading={save.isPending} disabled={!allowed}>
                {existing ? 'Save changes' : 'Create schedule'}
              </Button>
              <Link className="ui-btn" to={existing ? `/schedules/${existing.id}` : '/schedules'}>
                Cancel
              </Link>
            </div>
          </aside>
        </div>
      </form>
    </>
  )
}

/** The New schedule and Edit pages: loads the schedule to edit, or takes the Run tab's choices from the router state. */
export function ScheduleFormPage() {
  const { id } = useParams()
  const location = useLocation()
  const draft = (location.state ?? undefined) as ScheduleDraft | undefined
  if (id === undefined) return <ScheduleForm draft={draft} />
  return <EditSchedule id={id} />
}

function EditSchedule({ id }: { id: string }) {
  const query = useSchedule(id)
  if (query.isPending) return <Loading />
  if (query.isError) {
    if (query.error instanceof ApiError && query.error.status === 404) return <Note tone="error">Schedule not found</Note>
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }
  return <ScheduleForm existing={query.data} />
}
