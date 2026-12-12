// A run held outside its change windows starts early only when one person asks and a second person confirms.
// The server decides who may do each step; this shows the request and the refusals it gives back.
import { useState, type FormEvent } from 'react'
import { ApiError } from '../../api/error'
import type { RunDetail } from '../../api/types'
import { Button, Field, Note } from '../../ui'
import '../admin/connections.css'
import './changewindow.css'
import { useAskEmergencyStart, useConfirmEmergencyStart } from './actions'

const holdable: RunDetail['state'][] = ['planned', 'waiting_approval', 'queued']

export interface EmergencyStartProps {
  run: RunDetail
  /** Fetches the run again after an ask or a confirmation, and after a 409. */
  reload?(): void
}

export function EmergencyStart({ run, reload }: EmergencyStartProps) {
  const [asking, setAsking] = useState(false)
  const [reason, setReason] = useState('')
  const [error, setError] = useState('')
  const ask = useAskEmergencyStart(run.id)
  const confirm = useConfirmEmergencyStart(run.id)
  const busy = ask.isPending || confirm.isPending

  const windows = run.change_window
  if (!windows?.governed || run.kind === 'restore' || !holdable.includes(run.state)) return null
  const request = run.emergency_start

  // Runs an ask or a confirmation. A 409 means the run changed meanwhile: reload it and say what the server said.
  const perform = async (action: () => Promise<RunDetail>, onDone: () => void) => {
    setError('')
    try {
      await action()
      onDone()
      reload?.()
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 409) reload?.()
      setError(caught instanceof Error ? caught.message : 'The action did not work. Try again.')
    }
  }

  if (!request) {
    if (windows.open) return null
    if (!asking) {
      return (
        <div className="emergency-start">
          <Button onClick={() => setAsking(true)}>Emergency start</Button>
        </div>
      )
    }
    const submit = (event: FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      const trimmed = reason.trim()
      void perform(() => ask.mutateAsync({ reason: trimmed }), () => {
        setAsking(false)
        setReason('')
      })
    }
    return (
      <form className="emergency-start" onSubmit={submit}>
        <Field label="Reason (who needs this and why)">
          <textarea className="conn-textarea" required maxLength={300} rows={3} value={reason} onChange={(event) => setReason(event.target.value)} />
        </Field>
        <div className="emergency-start-actions">
          <Button type="submit" variant="primary" loading={busy}>
            Ask for emergency start
          </Button>
          <Button onClick={() => setAsking(false)}>Cancel</Button>
        </div>
        {error && <Note tone="error">{error}</Note>}
      </form>
    )
  }

  if (request.confirmed_by_name) {
    return (
      <div className="emergency-start">
        <Note tone="info">
          <p>{`Emergency start confirmed by ${request.confirmed_by_name} (asked by ${request.requested_by_name}: ${request.reason}).`}</p>
        </Note>
      </div>
    )
  }

  return (
    <div className="emergency-start">
      <Note tone="warning">
        <p>{`Emergency start asked by ${request.requested_by_name}: ${request.reason}. A second person must confirm it.`}</p>
      </Note>
      <div className="emergency-start-actions">
        <Button variant="primary" loading={busy} onClick={() => void perform(() => confirm.mutateAsync(), () => undefined)}>
          Confirm emergency start
        </Button>
      </div>
      {error && <Note tone="error">{error}</Note>}
    </div>
  )
}
