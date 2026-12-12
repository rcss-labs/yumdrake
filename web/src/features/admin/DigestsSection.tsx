import { useId, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { errorMessage } from '../../api/client'
import type { DigestSend, TeamDigest, TeamDigestInput } from '../../api/types'
import { Button, Card, Checkbox, ConfirmDialog, ErrorState, Field, Loading, Note, Select, TextInput } from '../../ui'
import { browserTimeZone, dayFull, timeZones } from '../schedules/scheduleTime'
import { useDeleteTeamDigest, useSaveTeamDigest, useTeamDigests } from './digestsQueries'
import './connections.css'
import './digests.css'

// The same date words as the audit log.
function formatWhen(iso: string): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) {
    return iso
  }
  return date.toLocaleString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' })
}

function scheduleOf(team: TeamDigest): string {
  if (!team.configured) return 'Not set'
  if (!team.enabled) return 'Off'
  return `${dayFull[team.weekday]}s at ${team.local_time}, ${team.timezone}`
}

function lastDigestOf(send: DigestSend | null): ReactNode {
  if (!send) return '—'
  const word = send.state === 'failed' ? 'Failed' : send.state === 'building' ? 'Building' : 'Queued'
  const by = send.summary_by === 'assistant' ? ', by the assistant' : send.summary_by === 'template' ? ', from the template' : ''
  return (
    <>
      <span>
        {word} {formatWhen(send.due_at)}
        {by}
      </span>
      {send.fallback_reason !== '' && <span className="digests-reason">{send.fallback_reason}</span>}
    </>
  )
}

function draftOf(team: TeamDigest): TeamDigestInput {
  return {
    enabled: team.enabled,
    weekday: team.weekday,
    local_time: team.local_time,
    timezone: team.timezone,
    use_assistant: team.use_assistant,
    webhook_url: team.webhook_url,
    webhook_secret: team.webhook_secret,
  }
}

interface DigestFormProps {
  team: TeamDigest
  assistantAvailable: boolean
  onDone: () => void
}

function DigestForm({ team, assistantAvailable, onDone }: DigestFormProps) {
  const save = useSaveTeamDigest()
  const remove = useDeleteTeamDigest()
  const [draft, setDraft] = useState<TeamDigestInput>(() => draftOf(team))
  const [error, setError] = useState('')
  const [confirmingStop, setConfirmingStop] = useState(false)
  const assistantHintId = useId()

  const update = <Key extends keyof TeamDigestInput>(key: Key, value: TeamDigestInput[Key]) => setDraft((current) => ({ ...current, [key]: value }))

  async function submit(event: FormEvent) {
    event.preventDefault()
    setError('')
    try {
      await save.mutateAsync({
        channel: team.channel,
        ...draft,
        timezone: draft.timezone.trim(),
        webhook_url: draft.webhook_url.trim(),
        webhook_secret: draft.webhook_secret.trim(),
      })
      onDone()
    } catch (failure) {
      setError(errorMessage(failure))
    }
  }

  async function stop() {
    setConfirmingStop(false)
    setError('')
    try {
      await remove.mutateAsync({ channel: team.channel })
      onDone()
    } catch (failure) {
      setError(errorMessage(failure))
    }
  }

  return (
    <>
      <form className="conn-form digests-form" onSubmit={(event) => void submit(event)} noValidate>
        <Checkbox label="Send a weekly digest" checked={draft.enabled} onChange={(event) => update('enabled', event.target.checked)} />
        <div className="conn-grid">
          <Field label="Day">
            <Select value={String(draft.weekday)} onChange={(event) => update('weekday', Number(event.target.value))}>
              {dayFull.map((name, index) => (
                <option key={name} value={String(index)}>
                  {name}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="Time" hint="In the time zone below, as HH:MM.">
            <TextInput type="time" value={draft.local_time} onChange={(event) => update('local_time', event.target.value)} />
          </Field>
          <Field label="Time zone">
            <Select value={draft.timezone} onChange={(event) => update('timezone', event.target.value)}>
              {timeZones(browserTimeZone(), [draft.timezone]).map((zone) => (
                <option key={zone} value={zone}>
                  {zone}
                </option>
              ))}
            </Select>
          </Field>
        </div>
        <div className="digests-assistant">
          <Checkbox
            label="Write it with the assistant"
            checked={draft.use_assistant}
            disabled={!assistantAvailable}
            aria-describedby={assistantAvailable ? undefined : assistantHintId}
            onChange={(event) => update('use_assistant', event.target.checked)}
          />
          {!assistantAvailable && (
            <p className="conn-hint" id={assistantHintId}>
              The assistant is off; the template is used.
            </p>
          )}
        </div>
        <div className="conn-grid">
          <Field label="Webhook URL (optional)">
            <TextInput autoComplete="off" value={draft.webhook_url} onChange={(event) => update('webhook_url', event.target.value)} />
          </Field>
          <Field label="Webhook secret name (optional)">
            <TextInput autoComplete="off" value={draft.webhook_secret} onChange={(event) => update('webhook_secret', event.target.value)} />
          </Field>
        </div>
        {error && <Note tone="error">{error}</Note>}
        <div className="conn-actions">
          <Button type="submit" variant="primary" loading={save.isPending}>
            Save
          </Button>
          <Button onClick={onDone}>Cancel</Button>
          {team.configured && (
            <Button variant="danger" loading={remove.isPending} onClick={() => setConfirmingStop(true)}>
              Stop digests
            </Button>
          )}
        </div>
      </form>
      <ConfirmDialog
        open={confirmingStop}
        title={`Stop the weekly digest of ${team.channel}?`}
        body="The digest setting for this team is removed. No digest is sent until it is set again."
        confirmLabel="Stop digests"
        danger
        onConfirm={() => void stop()}
        onCancel={() => setConfirmingStop(false)}
      />
    </>
  )
}

export function DigestsSection() {
  const digests = useTeamDigests()
  const [editing, setEditing] = useState<string | null>(null)
  const assistantAvailable = digests.data?.assistant_available ?? false

  return (
    <>
      <div className="conn-intro">
        <p>
          Each team is a Slack channel that jobs name in notify.slack. Once a week its digest says what shipped, what failed and why, the
          slow and flaky steps and any drift.
        </p>
        {digests.data && !assistantAvailable && <p>The assistant is off, so digests use the plain template.</p>}
      </div>
      {digests.isPending && <Loading />}
      {digests.error && <ErrorState error={digests.error} onRetry={() => void digests.refetch()} />}
      {digests.data && (
        <Card>
          <div className="ui-table-scroll">
            <table className="ui-table digests-table" aria-label="Team digests">
              <thead>
                <tr>
                  <th scope="col">Channel</th>
                  <th scope="col">Schedule</th>
                  <th scope="col">Written by</th>
                  <th scope="col">Last digest</th>
                  <th scope="col">Next</th>
                  <th scope="col" aria-label="Actions" />
                </tr>
              </thead>
              <tbody>
                {digests.data.teams.map((team) => (
                  <TeamRows
                    key={team.channel}
                    team={team}
                    assistantAvailable={assistantAvailable}
                    editing={editing === team.channel}
                    onEdit={() => setEditing(team.channel)}
                    onDone={() => setEditing(null)}
                  />
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
    </>
  )
}

interface TeamRowsProps {
  team: TeamDigest
  assistantAvailable: boolean
  editing: boolean
  onEdit: () => void
  onDone: () => void
}

function TeamRows({ team, assistantAvailable, editing, onEdit, onDone }: TeamRowsProps) {
  return (
    <>
      <tr>
        <td className="conn-name">{team.channel}</td>
        <td>{scheduleOf(team)}</td>
        <td>{!team.configured ? '—' : team.use_assistant && assistantAvailable ? 'Assistant' : 'Template'}</td>
        <td>{lastDigestOf(team.last_send)}</td>
        <td>{team.next_at ? formatWhen(team.next_at) : '—'}</td>
        <td>
          <Button size="sm" aria-label={`Edit digest of ${team.channel}`} onClick={onEdit}>
            Edit
          </Button>
        </td>
      </tr>
      {editing && (
        <tr className="digests-edit-row">
          <td colSpan={6}>
            <DigestForm team={team} assistantAvailable={assistantAvailable} onDone={onDone} />
          </td>
        </tr>
      )}
    </>
  )
}
