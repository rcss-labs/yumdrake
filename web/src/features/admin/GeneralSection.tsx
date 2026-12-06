import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { GeneralSettings, WeekStart } from '../../api/types'
import { Button, Card, ErrorState, Field, Loading, Note, Segmented, Select, TextInput } from '../../ui'
import { browserTimeZone, timeZones } from '../schedules/scheduleTime'
import { useGeneralSettings, useSaveGeneralSettings } from '../settings/queries'
import './connections.css'

function GeneralForm({ settings }: { settings: GeneralSettings }) {
  const save = useSaveGeneralSettings()
  const [weekStart, setWeekStart] = useState<WeekStart>(settings.week_start)
  const [timezone, setTimezone] = useState(settings.default_timezone)
  const [jobRepo, setJobRepo] = useState(settings.default_job_repo)
  const [jobBranch, setJobBranch] = useState(settings.default_job_branch)
  const [error, setError] = useState('')
  const [saved, setSaved] = useState(false)

  async function submit(event: FormEvent) {
    event.preventDefault()
    setError('')
    setSaved(false)
    try {
      await save.mutateAsync({
        week_start: weekStart,
        default_timezone: timezone,
        default_job_repo: jobRepo.trim(),
        default_job_branch: jobBranch.trim(),
      })
      setSaved(true)
    } catch (failure) {
      setError(errorMessage(failure))
    }
  }

  return (
    <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
      <div className="ui-field">
        {/* The group carries the same name for screen readers; this is the visible caption. */}
        <span className="ui-field-label" aria-hidden="true">
          First day of the week
        </span>
        <Segmented
          label="First day of the week"
          value={weekStart}
          onChange={(value) => setWeekStart(value as WeekStart)}
          options={[
            { value: 'sunday', label: 'Sunday' },
            { value: 'monday', label: 'Monday' },
          ]}
        />
      </div>
      <Field label="Default time zone" hint="A new schedule starts in this zone. Existing schedules keep their own.">
        <Select value={timezone} onChange={(event) => setTimezone(event.target.value)}>
          {timeZones(browserTimeZone(), [timezone]).map((candidate) => (
            <option key={candidate} value={candidate}>
              {candidate}
            </option>
          ))}
        </Select>
      </Field>
      <fieldset className="conn-group">
        <legend>Add job form</legend>
        <p className="conn-group-hint">
          What the Add job form on the Jobs screen starts with. A person can still change them for one job; the path to the YAML is
          always typed.
        </p>
        <div className="conn-grid">
          <Field label="Repository for a new job" hint="Owner and name, for example example-org/deploy-jobs. Empty for none.">
            <TextInput value={jobRepo} onChange={(event) => setJobRepo(event.target.value)} />
          </Field>
          <Field label="Branch for a new job" hint="Empty for main.">
            <TextInput value={jobBranch} onChange={(event) => setJobBranch(event.target.value)} />
          </Field>
        </div>
      </fieldset>
      {saved && <p className="conn-saved" role="status">Settings saved</p>}
      {error && <Note tone="error">{error}</Note>}
      <div className="conn-actions">
        <Button type="submit" variant="primary" loading={save.isPending}>
          Save
        </Button>
      </div>
    </form>
  )
}

export function GeneralSection() {
  const general = useGeneralSettings()
  return (
    <>
      <div className="conn-intro">
        <p>Settings for the whole instance. The Schedules screens and the Add job form use them for everyone.</p>
      </div>
      {general.isPending && <Loading />}
      {general.error && <ErrorState error={general.error} onRetry={() => void general.refetch()} />}
      {general.data && (
        <Card>
          <GeneralForm settings={general.data} />
        </Card>
      )}
    </>
  )
}
