import { useId, useState, type ReactNode } from 'react'
import { Button, Card, ErrorState, Loading, Note } from '../../ui'
import { feedLink, useCalendarFeed, useCreateCalendarFeed, useRevokeCalendarFeed } from './queries'

export interface SubscribePanelProps {
  /** The calendar page's filters; the link shown carries them. "" means not set. */
  environment: string
  label: string
  /** Said above the link when the page shows more than one environment or label can say. */
  note?: string
}

type CopyState = 'idle' | 'copied' | 'failed'

function formatWhen(iso: string | null): string {
  return iso ? new Date(iso).toLocaleString() : ''
}

// Describes the filters the shown link carries, in the words the page uses.
function filterSummary(environment: string, label: string): string {
  const filters = [environment && `environment ${environment}`, label && `label ${label}`].filter(Boolean)
  return filters.length === 0 ? 'This link shows every environment.' : `This link shows only ${filters.join(', ')}.`
}

/** The calendar page's "Subscribe" panel: makes, shows once, copies and turns off the person's feed link. */
export function SubscribePanel({ environment, label, note = '' }: SubscribePanelProps) {
  const headingId = useId()
  const feed = useCalendarFeed()
  const create = useCreateCalendarFeed()
  const revoke = useRevokeCalendarFeed()
  const [copy, setCopy] = useState<CopyState>('idle')
  const busy = create.isPending || revoke.isPending

  const makeLink = () => {
    setCopy('idle')
    create.mutate()
  }

  const makeNewLink = () => {
    if (window.confirm('Make a new link? The old one stops working.')) makeLink()
  }

  const turnOff = () => {
    if (!window.confirm('Turn off your calendar link? Calendars subscribed to it stop updating.')) return
    revoke.mutate(undefined, { onSuccess: () => create.reset() })
  }

  const copyLink = async (value: string) => {
    try {
      await navigator.clipboard.writeText(value)
      setCopy('copied')
    } catch {
      setCopy('failed')
    }
  }

  const replaceAndTurnOff = (
    <div className="cal-subscribe-actions">
      <Button onClick={makeNewLink} disabled={busy}>
        Make a new link
      </Button>
      <Button variant="danger" onClick={turnOff} disabled={busy}>
        Turn off link
      </Button>
    </div>
  )

  const errors = (
    <>
      {create.isError && <ErrorState error={create.error} />}
      {revoke.isError && <ErrorState error={revoke.error} />}
    </>
  )

  let body: ReactNode
  // The link just made is shown once and cannot be fetched again, so it goes first:
  // a failed refetch of the status must not hide it.
  if (create.data) {
    const link = feedLink(create.data.url, environment, label)
    const status = copy === 'copied' ? 'Copied' : copy === 'failed' ? 'Copy failed — select the link and copy it' : ''
    body = (
      <>
        <div className="cal-subscribe-link">
          <input className="cal-subscribe-input mono" aria-label="Calendar link" readOnly value={link} />
          <Button onClick={() => void copyLink(link)} disabled={busy}>
            Copy link
          </Button>
        </div>
        <p role="status" className="cal-subscribe-status">
          {status}
        </p>
        <Note>Keep this link private: anyone who has it sees these entries. It is shown only now; make a new link if you lose it.</Note>
        <p className="cal-subscribe-filters">{filterSummary(environment, label)}</p>
        {replaceAndTurnOff}
      </>
    )
  } else if (feed.isPending) {
    body = <Loading />
  } else if (feed.isError) {
    body = <ErrorState error={feed.error} onRetry={() => void feed.refetch()} />
  } else if (feed.data.exists) {
    body = (
      <>
        <p>
          Your link was made on {formatWhen(feed.data.created_at)},{' '}
          {feed.data.last_used_at ? `last fetched ${formatWhen(feed.data.last_used_at)}` : 'never fetched yet'}.
        </p>
        <p className="cal-subscribe-filters">For safety the link is shown only when it is made.</p>
        {replaceAndTurnOff}
      </>
    )
  } else {
    body = (
      <>
        <p>You have no calendar link yet.</p>
        <div className="cal-subscribe-actions">
          <Button variant="primary" onClick={makeLink} disabled={busy}>
            Make a link
          </Button>
        </div>
      </>
    )
  }

  return (
    <section className="cal-subscribe" aria-labelledby={headingId}>
      <Card>
        <h2 id={headingId}>Subscribe</h2>
        <p className="cal-subscribe-lead">
          Add freezes and scheduled runs to Google Calendar, Outlook or any calendar app that takes an iCal link.
        </p>
        {note !== '' && <p className="cal-subscribe-filters">{note}</p>}
        {body}
        {errors}
      </Card>
    </section>
  )
}
