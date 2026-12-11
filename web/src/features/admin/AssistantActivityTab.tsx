import { Link } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import type { AssistantActivityItem, AssistantOutcome } from '../../api/types'
import { Button, Card, DataTable, EmptyState, ErrorState, Field, Loading, Note, Select, StatusPill, Time, formatDuration, type DataColumn, type StatusKey } from '../../ui'
import type { ActivityTabProps } from './assistantTabs'
import { count, moneyFine } from './assistantFormat'
import { activityCsvHref, useAssistantActivity } from './assistantUsageQueries'
import { U } from './assistantUsageStrings'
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

const columns: DataColumn<AssistantActivityItem>[] = [
  { key: 'started', header: U.activity.started, render: (item) => <Time iso={item.started_at} /> },
  { key: 'person', header: U.activity.person, render: (item) => item.name },
  { key: 'asked', header: U.activity.askedAbout, render: (item) => <Asked item={item} /> },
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

export function AssistantActivityTab({ period, people, outcome, userId, onFilterChange }: ActivityTabProps) {
  const filter = { period, outcome, userId }
  const activity = useAssistantActivity(filter)
  const items = activity.data?.items ?? []

  return (
    <div>
      <div className="assistant-activity-filters">
        <Field label={U.activity.ended}>
          <Select
            value={outcome}
            onChange={(event) => onFilterChange({ outcome: event.target.value as AssistantOutcome | '', userId })}
          >
            <option value="">{U.activity.anyWay}</option>
            {outcomeOrder.map((key) => (
              <option key={key} value={key}>
                {U.outcomes[key]}
              </option>
            ))}
          </Select>
        </Field>
        <Field label={U.activity.person}>
          <Select value={String(userId)} onChange={(event) => onFilterChange({ outcome, userId: Number(event.target.value) })}>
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
        <Note>{U.activity.privacyNote}</Note>
        <a className="ui-btn ui-btn-default" href={activityCsvHref(filter)} download>
          {U.activity.exportCsv}
        </a>
      </div>

      {activity.isPending && <Loading />}
      {activity.isError && !activity.data && <ErrorState error={activity.error} onRetry={() => void activity.refetch()} />}
      {activity.data && (
        <Card flush className="assistant-activity-table">
          <DataTable
            label={U.activity.tableLabel}
            columns={columns}
            rows={items}
            rowKey={(item) => item.request_id}
            minWidth={960}
            empty={<EmptyState title={U.activity.empty} />}
          />
          {(activity.hasNextPage || activity.isFetchNextPageError) && (
            <div>
              <Button loading={activity.isFetchingNextPage} onClick={() => void activity.fetchNextPage()}>
                {U.activity.loadMore}
              </Button>
              {activity.isFetchNextPageError && (
                <span role="alert">
                  {errorMessage(activity.error)}
                </span>
              )}
            </div>
          )}
        </Card>
      )}
    </div>
  )
}
