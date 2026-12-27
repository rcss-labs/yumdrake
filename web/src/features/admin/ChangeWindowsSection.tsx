import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { ChangeWindow, ChangeWindowRequest } from '../../api/types'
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
  Select,
  TextInput,
  exactTime,
  useListView,
} from '../../ui'
import type { DataColumn, ListField } from '../../ui'
import { useGeneralSettings } from '../settings/queries'
import { dayShort } from '../schedules/scheduleTime'
import { useInventory } from './connectionsQueries'
import { useChangeWindows, useCreateChangeWindow, useDeleteChangeWindow, useUpdateChangeWindow } from './changeWindowsQueries'
import './connections.css'

/** Monday first, as the form lists them; the server numbers Sunday as 0. */
const weekdayOrder = [1, 2, 3, 4, 5, 6, 0]

function appliesTo(window: ChangeWindow): string {
  return window.environment !== '' ? `environment ${window.environment}` : `label ${window.label}`
}

function stateText(window: ChangeWindow): string {
  if (!window.enabled) return 'Disabled'
  if (window.open_now) return 'Open now'
  return window.next_opens_at ? `Opens ${exactTime(window.next_opens_at)}` : 'Closed'
}

type WindowState = 'open' | 'waiting' | 'closed' | 'disabled'
const windowState = (window: ChangeWindow): WindowState => (!window.enabled ? 'disabled' : window.open_now ? 'open' : window.next_opens_at ? 'waiting' : 'closed')
const windowStateWords: Record<WindowState, string> = { open: 'Open now', waiting: 'Opens later', closed: 'Closed', disabled: 'Disabled' }

const windowFields: ListField<ChangeWindow>[] = [
  { key: 'name', label: 'Name', sort: (window) => window.name },
  { key: 'environment', label: 'Environment', values: (window) => window.environment, empty: 'No environment' },
  { key: 'label', label: 'Label', values: (window) => window.label, empty: 'No label' },
  { key: 'applies', label: 'Applies to', sort: appliesTo },
  { key: 'state', label: 'State', values: windowState, valueLabel: (value) => windowStateWords[value as WindowState] ?? value, sort: (window) => windowStateWords[windowState(window)] },
  { key: 'opens', label: 'Next opens', kind: 'due', sort: (window) => window.next_opens_at },
]
const windowText = (window: ChangeWindow) => `${window.name} ${window.description}`

interface FormValues {
  name: string
  appliesTo: 'environment' | 'label'
  label: string
  weekdays: number[]
  start: string
  end: string
  enabled: boolean
}

function valuesOf(window: ChangeWindow | undefined): FormValues {
  if (window) {
    return {
      name: window.name,
      appliesTo: window.environment !== '' ? 'environment' : 'label',
      label: window.label,
      weekdays: window.weekdays,
      start: window.start,
      end: window.end,
      enabled: window.enabled,
    }
  }
  return {
    name: '',
    appliesTo: 'environment',
    label: '',
    weekdays: [1, 2, 3, 4, 5],
    start: '09:00',
    end: '17:00',
    enabled: true,
  }
}

function ChangeWindowForm({ window, onClose }: { window?: ChangeWindow; onClose: () => void }) {
  const inventory = useInventory()
  const settings = useGeneralSettings()
  const create = useCreateChangeWindow()
  const update = useUpdateChangeWindow()
  const environments = inventory.data?.environments ?? []
  const labels = [...new Set(environments.map((environment) => environment.label))]
  const [values, setValues] = useState<FormValues>(() => valuesOf(window))
  // The defaults are derived, not copied at open: the settings and inventory may still be loading when the form opens.
  const [pickedEnvironment, setPickedEnvironment] = useState<string>()
  const [pickedZone, setPickedZone] = useState<string>()
  const environment = pickedEnvironment ?? (window?.environment || environments[0]?.name || '')
  const timezone = pickedZone ?? window?.timezone ?? settings.data?.default_timezone ?? 'UTC'
  const [error, setError] = useState('')
  const set = (patch: Partial<FormValues>) => setValues((current) => ({ ...current, ...patch }))
  const pending = create.isPending || update.isPending

  // A window may name an environment or label the inventory no longer lists: keep it offered so it is not lost on save.
  const environmentOptions = [...new Set([...environments.map((candidate) => candidate.name), environment])].filter(Boolean)
  const labelOptions = [...new Set([...labels, values.label])].filter(Boolean)

  function toggleWeekday(day: number, on: boolean) {
    set({ weekdays: on ? [...values.weekdays, day].sort((a, b) => a - b) : values.weekdays.filter((current) => current !== day) })
  }

  async function submit(event: FormEvent) {
    event.preventDefault()
    setError('')
    const request: ChangeWindowRequest = {
      name: values.name.trim(),
      environment: values.appliesTo === 'environment' ? environment : '',
      label: values.appliesTo === 'label' ? values.label : '',
      weekdays: values.weekdays,
      start: values.start,
      end: values.end.trim(),
      timezone: timezone.trim(),
      enabled: values.enabled,
    }
    try {
      if (window) {
        await update.mutateAsync({ id: window.id, request })
      } else {
        await create.mutateAsync(request)
      }
      onClose()
    } catch (failure) {
      setError(errorMessage(failure))
    }
  }

  return (
    <Card>
      <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
        <h2>{window ? `Edit ${window.name}` : 'New change window'}</h2>
        <div className="conn-grid">
          <Field label="Name">
            <TextInput value={values.name} onChange={(event) => set({ name: event.target.value })} />
          </Field>
          <Field label="Time zone">
            <TextInput value={timezone} onChange={(event) => setPickedZone(event.target.value)} />
          </Field>
        </div>
        <fieldset className="conn-group">
          <legend>Applies to</legend>
          <div className="conn-grid">
            <div>
              <label className="ui-check">
                <input
                  type="radio"
                  name="change-window-applies-to"
                  checked={values.appliesTo === 'environment'}
                  onChange={() => set({ appliesTo: 'environment' })}
                />
                <span>Environment</span>
              </label>
              <label className="ui-check">
                <input
                  type="radio"
                  name="change-window-applies-to"
                  checked={values.appliesTo === 'label'}
                  onChange={() => set({ appliesTo: 'label' })}
                />
                <span>Label</span>
              </label>
            </div>
            {values.appliesTo === 'environment' ? (
              <Field label="Environment name">
                <Select value={environment} onChange={(event) => setPickedEnvironment(event.target.value)}>
                  {environmentOptions.map((name) => (
                    <option key={name} value={name}>
                      {name}
                    </option>
                  ))}
                </Select>
              </Field>
            ) : (
              <Field label="Label name">
                <Select value={values.label} onChange={(event) => set({ label: event.target.value })}>
                  {labelOptions.map((label) => (
                    <option key={label} value={label}>
                      {label}
                    </option>
                  ))}
                </Select>
              </Field>
            )}
          </div>
        </fieldset>
        <fieldset className="conn-group">
          <legend>Weekdays</legend>
          <div className="conn-grid">
            {weekdayOrder.map((day) => (
              <Checkbox
                key={day}
                label={dayShort[day]}
                checked={values.weekdays.includes(day)}
                onChange={(event) => toggleWeekday(day, event.target.checked)}
              />
            ))}
          </div>
        </fieldset>
        <div className="conn-grid">
          <Field label="Start">
            <TextInput placeholder="HH:MM" value={values.start} onChange={(event) => set({ start: event.target.value })} />
          </Field>
          <Field label="End" hint="24:00 for the end of the day.">
            <TextInput placeholder="HH:MM" value={values.end} onChange={(event) => set({ end: event.target.value })} />
          </Field>
        </div>
        <Checkbox label="Enabled" checked={values.enabled} onChange={(event) => set({ enabled: event.target.checked })} />
        {error && <Note tone="error">{error}</Note>}
        <div className="conn-actions">
          <Button type="submit" variant="primary" loading={pending}>
            Save
          </Button>
          <Button onClick={onClose}>Cancel</Button>
        </div>
      </form>
    </Card>
  )
}

export function ChangeWindowsSection() {
  const windows = useChangeWindows()
  const remove = useDeleteChangeWindow()
  const [form, setForm] = useState<ChangeWindow | 'new' | null>(null)
  const [deleting, setDeleting] = useState<ChangeWindow | null>(null)
  const list = useListView({ fields: windowFields, defaultSort: { key: 'name', direction: 'asc' }, text: windowText })
  const all = windows.data?.windows ?? []
  const shown = list.apply(all)

  function confirmDelete() {
    if (deleting) remove.mutate(deleting.id)
    setDeleting(null)
  }

  const columns: DataColumn<ChangeWindow>[] = [
    { key: 'name', header: 'Name', sortKey: 'name', render: (window) => <span className="conn-name">{window.name}</span> },
    { key: 'applies', header: 'Applies to', sortKey: 'applies', render: (window) => appliesTo(window) },
    { key: 'when', header: 'When', render: (window) => window.description },
    { key: 'state', header: 'State', sortKey: 'state', render: (window) => stateText(window) },
    {
      key: 'edit',
      header: 'Edit',
      render: (window) => (
        <Button size="sm" aria-label={`Edit ${window.name}`} onClick={() => setForm(window)}>
          Edit
        </Button>
      ),
    },
    {
      key: 'delete',
      header: 'Delete',
      render: (window) => (
        <Button size="sm" variant="danger" aria-label={`Delete ${window.name}`} onClick={() => setDeleting(window)}>
          Delete
        </Button>
      ),
    },
  ]

  return (
    <>
      <div className="conn-intro">
        <h2>Change windows</h2>
        <p>
          Runs in these environments start only while a window is open. A run started outside waits in the queue; an emergency start needs a
          second person.
        </p>
        {form === null && (
          <Button variant="primary" onClick={() => setForm('new')}>
            New change window
          </Button>
        )}
      </div>
      {form !== null && (
        <ChangeWindowForm key={form === 'new' ? 'new' : form.id} window={form === 'new' ? undefined : form} onClose={() => setForm(null)} />
      )}
      {remove.error && <Note tone="error">{errorMessage(remove.error)}</Note>}
      {windows.isPending && <Loading />}
      {windows.error && <ErrorState error={windows.error} onRetry={() => void windows.refetch()} />}
      {windows.data && (all.length > 0 || list.filtered) && <FilterBar list={list} rows={all} shown={shown.length} noun={['window', 'windows']} searchLabel="Search change windows" />}
      {windows.data && (
        <Card flush>
          <DataTable
            label="Change windows"
            columns={columns}
            rows={shown}
            rowKey={(window) => window.id}
            minWidth={880}
            sorting={list.sorting}
            empty={<EmptyState title={list.filtered ? 'No change windows match.' : 'No change windows. Runs start whenever they are queued.'} />}
          />
        </Card>
      )}
      <ConfirmDialog
        open={deleting !== null}
        title={`Delete ${deleting?.name ?? ''}?`}
        body="This removes the change window for good. Other windows are not affected."
        confirmLabel="Delete change window"
        danger
        onConfirm={confirmDelete}
        onCancel={() => setDeleting(null)}
      />
    </>
  )
}
