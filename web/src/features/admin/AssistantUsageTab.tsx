import { useId, useState } from 'react'
import type { AssistantGroupRow, AssistantPersonRow, AssistantSubjectUsageView } from '../../api/types'
import { BarChart, Button, Card, DataTable, EmptyState, ErrorState, FilterBar, Meter, Segmented, Time, useListView } from '../../ui'
import type { BarChartDay, DataColumn, ListField } from '../../ui'
import type { UsageTabProps } from './assistantTabs'
import { count as units, dayLabels, money, percentOf } from './assistantFormat'
import { Avatar, SeatDots, ShareBar, SkeletonCard } from './assistantParts'
import { useAssistantSubjectUsage } from './assistantUsageQueries'
import { U } from './assistantUsageStrings'
import './assistant-parts.css'
import './assistant-overview.css'
import './assistant-usage.css'

type View = 'people' | 'groups'

// The server answers with every person of the period at once, so these filters and sorts see the whole list.
const personFields: ListField<AssistantPersonRow>[] = [
  { key: 'name', label: U.usage.person, sort: (row) => row.name },
  { key: 'group', label: 'Group', values: (row) => row.groups, empty: 'No group', sort: (row) => row.groups.join(', ') || null },
  { key: 'answers', label: U.usage.answers, kind: 'number', sort: (row) => row.answers },
  { key: 'spent', label: U.usage.spent, kind: 'number', sort: (row) => row.cost_usd },
  { key: 'today', label: U.usage.usedToday, kind: 'number', sort: (row) => row.units_today },
  { key: 'limit', label: U.usage.limitReached, kind: 'number', sort: (row) => row.limit_hits },
  { key: 'last', label: U.usage.lastAnswer, kind: 'time', time: (row) => row.last_at, sort: (row) => row.last_at },
]
const personText = (row: AssistantPersonRow) => `${row.name} ${row.email}`

function chartDays(days: AssistantSubjectUsageView['days'], limit: number | null): BarChartDay[] {
  return days.map((day) => {
    const full = limit !== null && limit > 0 && day.units >= limit
    return { ...dayLabels(day.day), values: [{ key: full ? 'full' : 'units', value: day.units }] }
  })
}

function ShareCell({ percent }: { percent: number }) {
  return (
    <div className="usage-bar-cell">
      <ShareBar percent={percent} />
      <span className="num usage-bar-text">{percent}%</span>
    </div>
  )
}

interface Subject {
  id: number
  name: string
  answers: number
  cost_usd: number
  limit_hits: number
  sub?: string
}

interface PanelProps {
  view: View
  subject: Subject
  panelId: string
  usage: NonNullable<UsageTabProps['usage']>
  period: UsageTabProps['period']
  onOpenActivity: UsageTabProps['onOpenActivity']
}

/** The chart of one person's or one group's days, with the limit as a reference line for a person. */
function DaysChart({ view, detail, limit }: { view: View; detail: AssistantSubjectUsageView; limit: number | null }) {
  return (
    <div className="usage-chart">
      <BarChart
        caption={view === 'people' ? U.usage.perDayAgainstLimit : U.usage.perDayGroup}
        height={160}
        formatValue={units}
        emptyText={U.usage.noUnits}
        reference={limit === null ? undefined : { value: limit, label: U.usage.dailyLimitSeries(units(limit)) }}
        days={chartDays(detail.days, limit)}
        series={
          limit === null
            ? [{ key: 'units', label: U.usage.unitsSeries, color: 'var(--accent)' }]
            : [
                { key: 'units', label: U.usage.unitsSeries, color: 'var(--accent)' },
                { key: 'full', label: U.usage.fullDaySeries, color: 'var(--bad)' },
              ]
        }
      />
      <p className="usage-note">{limit === null ? U.usage.groupLimitNote : U.usage.fullDaysNote}</p>
    </div>
  )
}

function PersonCard({ panelId, subject, usage, period, onOpenActivity }: PanelProps) {
  const detail = useAssistantSubjectUsage('people', subject.id, period)
  const busiest = detail.data ? Math.max(0, ...detail.data.days.map((day) => day.units)) : 0
  const topics = detail.data?.tasks.slice(0, 3) ?? []
  return (
    <section id={panelId} className="usage-person aov-card" aria-label={subject.name} aria-live="polite">
      <header className="usage-person-head">
        <Avatar name={subject.name} large />
        <div>
          <h3 className="aov-h2">{subject.name}</h3>
          {subject.sub && <p className="usage-sub">{subject.sub}</p>}
        </div>
      </header>
      <div className="usage-figures">
        <div>
          <p className="usage-label">{U.usage.answers}</p>
          <p className="usage-figure num">{units(subject.answers)}</p>
        </div>
        <div>
          <p className="usage-label">{U.usage.spent}</p>
          <p className="usage-figure num">{money(subject.cost_usd)}</p>
          <p className="usage-sub">{U.usage.ofAllSpend(percentOf(subject.cost_usd, usage.totals.cost_usd))}</p>
        </div>
        <div>
          <p className="usage-label">{U.usage.busiestDay}</p>
          <p className="usage-figure num">{detail.data ? units(busiest) : '…'}</p>
          <p className="usage-sub">{U.usage.unitsUnit}</p>
        </div>
      </div>
      {detail.isPending && <SkeletonCard className="usage-skeleton-chart" />}
      {detail.isError && <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />}
      {detail.data && <DaysChart view="people" detail={detail.data} limit={usage.daily_limit_units} />}
      <div>
        <p className="usage-label">{U.usage.asksMostAboutShort}</p>
        {detail.data && topics.length === 0 ? (
          <p className="usage-sub">{U.usage.noTopics}</p>
        ) : (
          <ul className="usage-topics" aria-label={U.usage.asksMostAboutShort}>
            {topics.map((row) => (
              <li key={row.task}>{U.tasks[row.task]}</li>
            ))}
          </ul>
        )}
      </div>
      <Button className="usage-wide-button" onClick={() => onOpenActivity({ userId: subject.id })}>
        {U.usage.seeTheirAnswers}
      </Button>
    </section>
  )
}

function GroupDetail({ panelId, subject, period }: PanelProps) {
  const detail = useAssistantSubjectUsage('groups', subject.id, period)
  const members = (detail.data?.member_costs ?? []).map((member) => ({
    key: String(member.user_id),
    name: member.name,
    percent: percentOf(member.cost_usd, subject.cost_usd),
  }))
  return (
    <section id={panelId} className="aov-card usage-group-detail" aria-label={subject.name} aria-live="polite">
      <header className="usage-group-head">
        <h3 className="aov-h2">{U.usage.groupChart(subject.name)}</h3>
        <span className="usage-sub">{U.usage.groupLimitNote}</span>
      </header>
      {detail.isPending && <SkeletonCard className="usage-skeleton-chart" />}
      {detail.isError && <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />}
      {detail.data && (
        <div className="usage-detail">
          <DaysChart view="groups" detail={detail.data} limit={null} />
          <div>
            <h4 className="usage-label">{U.usage.membersSpend}</h4>
            <ul className="usage-split" aria-label={U.usage.membersSpend}>
              {members.map((member) => (
                <li key={member.key}>
                  <span className="usage-split-name">{member.name}</span>
                  <ShareBar percent={member.percent} />
                  <span className="num usage-split-percent">{member.percent}%</span>
                </li>
              ))}
            </ul>
          </div>
        </div>
      )}
    </section>
  )
}

function UsageSkeleton() {
  return (
    <div className="usage-tab" aria-busy="true">
      <span className="ui-visually-hidden" role="status">
        {U.usage.loading}
      </span>
      <div className="usage-toolbar-skeleton" aria-hidden="true">
        <span className="ap-skeleton usage-skeleton-toolbar" />
      </div>
      <div className="usage-grid">
        <SkeletonCard className="usage-skeleton-table" />
        <SkeletonCard className="usage-skeleton-side" />
      </div>
    </div>
  )
}

export function AssistantUsageTab({ usage, period, onOpenActivity, onOpenSettings }: UsageTabProps) {
  const [view, setView] = useState<View>('people')
  const [personId, setPersonId] = useState(0)
  const [groupId, setGroupId] = useState(0)
  const panelId = useId()
  // Its own address names, so nothing here is read by another tab that shares the address.
  const list = useListView({ fields: personFields, defaultSort: { key: 'spent', direction: 'desc' }, text: personText, prefix: 'people-' })

  if (usage === undefined) return <UsageSkeleton />
  // The server lists every group that has members, so an unused period still has groups.
  if (usage.totals.answers === 0) {
    return <EmptyState title={U.usage.empty} />
  }

  const group = usage.groups.find((row) => row.group_id === groupId) ?? usage.groups[0]
  const totalCost = usage.totals.cost_usd
  const shownPeople = list.apply(usage.people)
  // The details are of a person the table shows; when the filter hides the chosen one, the first one shown stands in.
  const person = shownPeople.find((row) => row.user_id === personId) ?? shownPeople[0]
  const notUsed = usage.totals.granted_people - usage.totals.active_people

  const personColumns: DataColumn<AssistantPersonRow>[] = [
    {
      key: 'name',
      header: U.usage.person,
      sortKey: 'name',
      render: (row) => (
        <button
          type="button"
          className="usage-name"
          aria-controls={panelId}
          aria-current={row.user_id === person?.user_id || undefined}
          onClick={() => setPersonId(row.user_id)}
        >
          <Avatar name={row.name} />
          {row.name}
        </button>
      ),
    },
    { key: 'groups', header: U.usage.groups, sortKey: 'group', render: (row) => row.groups.join(', ') || '—' },
    { key: 'answers', header: U.usage.answers, sortKey: 'answers', className: 'num', render: (row) => units(row.answers) },
    { key: 'spent', header: U.usage.spent, sortKey: 'spent', className: 'num', render: (row) => money(row.cost_usd) },
    { key: 'share', header: U.usage.share, sortKey: 'spent', render: (row) => <ShareCell percent={percentOf(row.cost_usd, totalCost)} /> },
    {
      key: 'today',
      header: U.usage.usedToday,
      sortKey: 'today',
      render: (row) => (
        <div className="usage-bar-cell">
          <Meter value={row.units_today} max={usage.daily_limit_units} label={`${row.name}: ${U.usage.usedToday.toLowerCase()}`} />
          <span className="num usage-bar-text">{units(row.units_today)}</span>
        </div>
      ),
    },
    {
      key: 'limit',
      header: U.usage.limitReached,
      sortKey: 'limit',
      className: 'num',
      render: (row) =>
        row.limit_hits === 0 ? <span className="usage-sub">{U.usage.never}</span> : <span className="usage-hits">{U.usage.timesReached(row.limit_hits)}</span>,
    },
    { key: 'last', header: U.usage.lastAnswer, sortKey: 'last', render: (row) => <Time iso={row.last_at} /> },
  ]

  return (
    <div className="usage-tab">
      <div className="usage-toolbar">
        <Segmented
          label={U.usage.show}
          value={view}
          onChange={(value) => setView(value === 'groups' ? 'groups' : 'people')}
          options={[
            { value: 'people', label: U.usage.byPerson },
            { value: 'groups', label: U.usage.byGroup },
          ]}
        />
        <div className="usage-limit">
          <span>{U.usage.dailyLimit(units(usage.daily_limit_units))}</span>
          <Button size="sm" onClick={onOpenSettings}>
            {U.usage.changeLimits}
          </Button>
        </div>
      </div>

      {view === 'people' && (usage.people.length > 0 || list.filtered) && (
        <div className="usage-grid">
          <Card flush className="usage-table-card">
            <FilterBar list={list} rows={usage.people} shown={shownPeople.length} noun={['person', 'people']} searchLabel="Search people" />
            <DataTable
              label={U.usage.person}
              columns={personColumns}
              rows={shownPeople}
              sorting={list.sorting}
              rowKey={(row) => row.user_id}
              rowKind={(row) => (row.user_id === person?.user_id ? 'selected' : undefined)}
              minWidth={880}
              empty={list.filtered ? <EmptyState title="No people match" /> : null}
            />
            {notUsed > 0 && <p className="usage-table-note">{U.usage.notUsed(notUsed)}</p>}
          </Card>
          {person && (
            <PersonCard
              panelId={panelId}
              view="people"
              subject={{
                id: person.user_id,
                name: person.name,
                answers: person.answers,
                cost_usd: person.cost_usd,
                limit_hits: person.limit_hits,
                sub: person.groups.join(', ') || person.email,
              }}
              usage={usage}
              period={period}
              onOpenActivity={onOpenActivity}
            />
          )}
        </div>
      )}

      {view === 'groups' && group && (
        <>
          <div className="usage-groups">
            {usage.groups.map((row: AssistantGroupRow) => (
              <button
                key={row.group_id}
                type="button"
                className="usage-group-card aov-card"
                aria-pressed={row.group_id === group.group_id}
                aria-controls={panelId}
                onClick={() => setGroupId(row.group_id)}
              >
                <span className="usage-group-top">
                  <span className="aov-h2">{row.name}</span>
                  <span className="usage-sub">{U.usage.percentOfSpend(percentOf(row.cost_usd, totalCost))}</span>
                </span>
                <span className="usage-group-spent num">{money(row.cost_usd)}</span>
                <SeatDots filled={row.active} total={row.members} />
                <span className="usage-sub">
                  {`${U.usage.activeUsing(row.active, row.members)} · ${U.usage.perActive(money(row.active > 0 ? row.cost_usd / row.active : 0))}`}
                </span>
              </button>
            ))}
          </div>
          <GroupDetail
            panelId={panelId}
            view="groups"
            subject={{
              id: group.group_id,
              name: group.name,
              answers: group.answers,
              cost_usd: group.cost_usd,
              limit_hits: group.limit_hits,
              sub: U.usage.activeOf(group.active, group.members),
            }}
            usage={usage}
            period={period}
            onOpenActivity={onOpenActivity}
          />
          <p className="usage-note">{U.usage.groupsNote}</p>
        </>
      )}
    </div>
  )
}
