import { Link } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import type { AssistantActivityItem, AssistantOutcome } from '../../api/types'
import { Button, Card, DataTable, EmptyState, ErrorState, Field, Note, Select, StatusPill, Time, formatDuration, type DataColumn, type StatusKey } from '../../ui'
import type { ActivityTabProps } from './assistantTabs'
import { count, modelName, moneyFine, slotOfTask } from './assistantFormat'
import { SkeletonCard } from './assistantParts'
import { activityCsvHref, useAssistantActivity } from './assistantUsageQueries'
import { U } from './assistantUsageStrings'
import './assistant-parts.css'
import './assistant-overview.css'
import './assistant-activity.css'

const outcomeOrder: AssistantOutcome[] = ['open', 'done', 'error', 'cancelled', 'budget', 'timeout']

// The pill draws the shape and tone of the closest run status; the text is the assistant's own outcome.
const outcomeStatus: Record<AssistantOutcome, StatusKey> = {
  open: 'running',
  done: 'succeeded',
  error: 'failed',
  cancelled: 'cancelled',
  budget: 'needs_reconciliation',
  timeout: 'expired',
}

function Asked({ item }: { item: AssistantActivityItem }) {
  return (
    <>
      <div>{U.tasks[item.task]}</div>
      {item.run_id !== undefined && (
        <div>
          <Link to={`/runs/${item.run_id}`}>{U.activity.run(item.run_id)}</Link>
        </div>
      )}
      {item.job_id !== undefined && (
        <div>
          <Link to={`/jobs/${item.job_id}`}>{U.activity.job(item.job_id)}</Link>
        </div>
      )}
    </>
  )
}

const outcomeDots: Record<AssistantOutcome, string> = {
  open: 'var(--run)',
  done: 'var(--ok)',
  error: 'var(--bad)',
  cancelled: 'var(--mute)',
  budget: 'var(--wait)',
  timeout: 'var(--ink)',
}

function Model({ item }: { item: AssistantActivityItem }) {
  const slot = slotOfTask(item.task)
  return (
    <>
      <span className={`act-model act-model-${slot}`}>{slot === 'deep' ? U.activity.modelDeep : U.activity.modelFast}</span>
      <div className="act-model-name">{modelName(item.model)}</div>
    </>
  )
}

const columns: DataColumn<AssistantActivityItem>[] = [
  { key: 'started', header: U.activity.started, render: (item) => <Time iso={item.started_at} /> },
  { key: 'person', header: U.activity.person, render: (item) => item.name },
  { key: 'asked', header: U.activity.askedAbout, render: (item) => <Asked item={item} /> },
  { key: 'model', header: U.activity.model, render: (item) => <Model item={item} /> },
  { key: 'reads', header: U.activity.reads, className: 'num', render: (item) => count(item.reads) },
  { key: 'units', header: U.activity.units, className: 'num', render: (item) => count(item.units) },
  { key: 'cost', header: U.activity.cost, className: 'num', render: (item) => moneyFine(item.cost_usd) },
  {
    key: 'time',
    header: U.activity.time,
    className: 'num',
    render: (item) =>
      item.ended_at === null
        ? '—'
        : formatDuration(Date.parse(item.ended_at) - Date.parse(item.started_at)),
  },
  {
    key: 'ended',
    header: U.activity.ended,
    render: (item) => <StatusPill status={outcomeStatus[item.outcome]} label={U.outcomes[item.outcome]} />,
  },
  { key: 'action', header: U.activity.actionUsed, render: (item) => (item.card_used === '' ? '—' : U.cards[item.card_used]) },
]

export function AssistantActivityTab({ period, people, outcomes, outcome, userId, onFilterChange }: ActivityTabProps) {
  const filter = { period, outcome, userId }
  const activity = useAssistantActivity(filter)
  const items = activity.data?.items ?? []
  // The counts are for everyone, so they would contradict a list narrowed to one person.
  const counts = userId === 0 ? outcomes : undefined
  const total = counts === undefined ? 0 : outcomeOrder.reduce((sum, key) => sum + counts[key], 0)

  const chip = (key: AssistantOutcome | '', label: string, number: number | undefined) => (
    <button
      key={key || 'all'}
      type="button"
      className="act-chip"
      aria-pressed={outcome === key}
      onClick={() => onFilterChange({ outcome: key, userId })}
    >
      {key !== '' && <span className="act-dot" style={{ background: outcomeDots[key] }} aria-hidden="true" />}
      {label}
      {number !== undefined && <span className="num act-chip-count">{count(number)}</span>}
    </button>
  )

  return (
    <div className="act">
      <div className="act-filters">
        <div className="act-chips" role="group" aria-label={U.activity.chipsLabel}>
          {chip('', U.activity.allAnswers, counts === undefined ? undefined : total)}
          {outcomeOrder.map((key) => chip(key, U.outcomes[key], counts?.[key]))}
        </div>
        <div className="act-actions">
          <Field label={U.activity.person}>
            <Select size="sm" value={String(userId)} onChange={(event) => onFilterChange({ outcome, userId: Number(event.target.value) })}>
              <option value="0">{U.activity.everyone}</option>
              {userId !== 0 && !people.some((person) => person.user_id === userId) && (
                <option value={String(userId)}>{U.activity.unknownPerson(userId)}</option>
              )}
              {people.map((person) => (
                <option key={person.user_id} value={String(person.user_id)}>
                  {person.name}
                </option>
              ))}
            </Select>
          </Field>
          <a className="ui-btn ui-btn-default ui-btn-sm" href={activityCsvHref(filter)} download>
            {U.activity.exportCsv}
          </a>
        </div>
      </div>
      <Note className="act-note">{U.activity.privacyNote}</Note>

      {activity.isPending && (
        <Card flush className="act-skeleton" aria-busy="true">
          <span className="ui-visually-hidden" role="status">
            {U.activity.loading}
          </span>
          {Array.from({ length: 8 }, (_, index) => (
            <SkeletonCard key={index} className="act-skeleton-row">
              <span className="ap-skeleton ap-skeleton-block" />
            </SkeletonCard>
          ))}
        </Card>
      )}
      {activity.isError && !activity.data && <ErrorState error={activity.error} onRetry={() => void activity.refetch()} />}
      {activity.data && (
        <Card flush className="assistant-activity-table">
          <DataTable
            label={U.activity.tableLabel}
            columns={columns}
            rows={items}
            rowKey={(item) => item.request_id}
            minWidth={1040}
            empty={<EmptyState title={U.activity.empty} />}
          />
          {(activity.hasNextPage || activity.isFetchNextPageError) && (
            <div className="act-more">
              <Button loading={activity.isFetchingNextPage} onClick={() => void activity.fetchNextPage()}>
                {U.activity.loadMore}
              </Button>
              {activity.isFetchNextPageError && <span role="alert">{errorMessage(activity.error)}</span>}
            </div>
          )}
        </Card>
      )}
    </div>
  )
}
