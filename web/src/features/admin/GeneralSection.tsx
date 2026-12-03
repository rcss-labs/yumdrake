import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { GeneralSettings, WeekStart } from '../../api/types'
import { Button, Card, ErrorState, Field, Loading, Note, Segmented, Select } from '../../ui'
import { browserTimeZone, timeZones } from '../schedules/scheduleTime'
import { useGeneralSettings, useSaveGeneralSettings } from '../settings/queries'
import './connections.css'

function GeneralForm({ settings }: { settings: GeneralSettings }) {
  const save = useSaveGeneralSettings()
  const [weekStart, setWeekStart] = useState<WeekStart>(settings.week_start)
  const [timezone, setTimezone] = useState(settings.default_timezone)
  const [error, setError] = useState('')
  const [saved, setSaved] = useState(false)

  async function submit(event: FormEvent) {
    event.preventDefault()
    setError('')
    setSaved(false)
    try {
      await save.mutateAsync({ week_start: weekStart, default_timezone: timezone })
      setSaved(true)
    } catch (failure) {
      setError(errorMessage(failure))
    }
  }

  return (
    <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
      <Segmented
        label="First day of the week"
        value={weekStart}
        onChange={(value) => setWeekStart(value as WeekStart)}
        options={[
          { value: 'sunday', label: 'Sunday' },
          { value: 'monday', label: 'Monday' },
        ]}
      />
      <Field label="Default time zone" hint="A new schedule starts in this zone. Existing schedules keep their own.">
        <Select value={timezone} onChange={(event) => setTimezone(event.target.value)}>
          {timeZones(browserTimeZone(), [timezone]).map((candidate) => (
            <option key={candidate} value={candidate}>
              {candidate}
            </option>
          ))}
        </Select>
      </Field>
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
        <p>Settings for the whole instance. The Schedules screens use them for everyone.</p>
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
