import { useState } from 'react'
import type { AssistantGroupRow, AssistantPersonRow, AssistantSubjectUsageView } from '../../api/types'
import { BarChart, Button, DataTable, EmptyState, ErrorState, Loading, Segmented, StatTile, Time } from '../../ui'
import type { BarChartDay, DataColumn } from '../../ui'
import type { UsageTabProps } from './assistantTabs'
import { useAssistantSubjectUsage } from './assistantUsageQueries'
import { U } from './assistantUsageStrings'
import './assistant-usage.css'

type View = 'people' | 'groups'

const money = (usd: number) => `$${usd.toFixed(2)}`
const units = (count: number) => Math.round(count).toLocaleString('en-US')
const percentOf = (part: number, whole: number) => (whole > 0 ? Math.round((part / whole) * 100) : 0)

const months = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December']

/** "2026-12-01" as the chart's short and full labels, without going through a time zone. */
function dayLabels(day: string): { label: string; title: string } {
  const [year, month, date] = day.split('-').map(Number)
  const name = months[(month ?? 1) - 1] ?? ''
  return { label: `${date} ${name.slice(0, 3)}`, title: `${date} ${name} ${year}` }
}

function chartDays(days: AssistantSubjectUsageView['days'], limit: number | null): BarChartDay[] {
  return days.map((day) => {
    const full = limit !== null && limit > 0 && day.units >= limit
    return { ...dayLabels(day.day), values: [{ key: full ? 'full' : 'units', value: day.units }] }
  })
}

function UsageBar({ value, limit, label }: { value: number; limit: number; label: string }) {
  const ratio = limit > 0 ? value / limit : 0
  const tone = ratio >= 1 ? 'usage-bar-full' : ratio >= 0.75 ? 'usage-bar-warn' : ''
  return (
    <div className="usage-bar-cell">
      <div
        role="meter"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={limit}
        aria-valuenow={Math.min(value, limit)}
        className={`usage-bar ${tone}`.trim()}
      >
        <span style={{ width: `${Math.min(100, ratio * 100)}%` }} />
      </div>
      <span className="num usage-bar-text">{units(value)}</span>
    </div>
  )
}

function ShareBar({ percent }: { percent: number }) {
  return (
    <div className="usage-bar-cell">
      <div className="usage-bar usage-bar-share" aria-hidden="true">
        <span style={{ width: `${percent}%` }} />
      </div>
      <span className="num usage-bar-text">{percent}%</span>
    </div>
  )
}

function SplitList({ label, items }: { label: string; items: { key: string; name: string; percent: number }[] }) {
  return (
    <ul className="usage-split" aria-label={label}>
      {items.map((item) => (
        <li key={item.key}>
          <span className="usage-split-name">{item.name}</span>
          <span className="usage-bar usage-bar-share" aria-hidden="true">
            <span style={{ width: `${item.percent}%` }} />
          </span>
          <span className="num usage-split-percent">{item.percent}%</span>
        </li>
      ))}
    </ul>
  )
}

interface PanelProps {
  view: View
  subject: { id: number; name: string; answers: number; cost_usd: number; limit_hits: number; sub?: string }
  usage: UsageTabProps['usage']
  period: UsageTabProps['period']
  onOpenActivity: UsageTabProps['onOpenActivity']
  onOpenSettings: UsageTabProps['onOpenSettings']
}

function DetailPanel({ view, subject, usage, period, onOpenActivity, onOpenSettings }: PanelProps) {
  const detail = useAssistantSubjectUsage(view, subject.id, period)
  const limit = view === 'people' ? usage.daily_limit_units : null
  const busiest = detail.data ? Math.max(0, ...detail.data.days.map((day) => day.units)) : 0

  let split: { label: string; items: { key: string; name: string; percent: number }[] } | null = null
  if (detail.data) {
    if (view === 'people') {
      const total = detail.data.tasks.reduce((sum, row) => sum + row.answers, 0)
      split = {
        label: U.usage.whatTheyAsk,
        items: detail.data.tasks.map((row) => ({ key: row.task, name: U.tasks[row.task], percent: percentOf(row.answers, total) })),
      }
    } else {
      split = {
        label: U.usage.membersSpend,
        items: (detail.data.member_costs ?? []).map((member) => ({
          key: String(member.user_id),
          name: member.name,
          percent: percentOf(member.cost_usd, subject.cost_usd),
        })),
      }
    }
  }

  return (
    <section className="usage-panel" aria-label={subject.name}>
      <header className="usage-panel-head">
        <div>
          <h3>{subject.name}</h3>
          {subject.sub && <p className="usage-panel-sub">{subject.sub}</p>}
        </div>
        <div className="usage-panel-actions">
          {view === 'people' && <Button size="sm" onClick={() => onOpenActivity({ userId: subject.id })}>{U.usage.seeTheirAnswers}</Button>}
          <Button size="sm" onClick={onOpenSettings}>{U.usage.changeLimits}</Button>
        </div>
      </header>
      <div className="usage-tiles">
        <StatTile label={U.usage.answers} value={units(subject.answers)} />
        <StatTile
          label={U.usage.spent}
          value={money(subject.cost_usd)}
          comparison={U.usage.ofAllSpend(percentOf(subject.cost_usd, usage.totals.cost_usd))}
        />
        <StatTile label={U.usage.busiestDay} value={detail.data ? units(busiest) : undefined} empty="…" comparison="units" />
        <StatTile
          label={U.usage.limitReached}
          value={subject.limit_hits === 0 ? U.usage.never : U.usage.timesReached(subject.limit_hits)}
        />
      </div>
      {detail.isPending && <Loading />}
      {detail.isError && <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />}
      {detail.data && (
        <div className="usage-detail">
          <div className="usage-chart">
            <BarChart
              caption={view === 'people' ? U.usage.perDayAgainstLimit : U.usage.perDayGroup}
              height={160}
              formatValue={units}
              reference={limit === null ? undefined : { value: limit, label: `Daily limit ${units(limit)}` }}
              days={chartDays(detail.data.days, limit)}
              series={
                limit === null
                  ? [{ key: 'units', label: 'Units', color: 'var(--run)' }]
                  : [
                      { key: 'units', label: 'Units', color: 'var(--run)' },
                      { key: 'full', label: 'Full day', color: 'var(--bad)' },
                    ]
              }
            />
            <p className="usage-note">
              {limit === null ? U.usage.groupLimitNote : `${U.usage.dailyLimit(units(limit))}. ${U.usage.fullDaysNote}`}
            </p>
          </div>
          {split && (
            <div className="usage-split-box">
              <h4>{split.label}</h4>
              <SplitList label={split.label} items={split.items} />
            </div>
          )}
        </div>
      )}
    </section>
  )
}

export function AssistantUsageTab({ usage, period, onOpenActivity, onOpenSettings }: UsageTabProps) {
  const [view, setView] = useState<View>('people')
  const [personId, setPersonId] = useState(0)
  const [groupId, setGroupId] = useState(0)

  if (usage.people.length === 0 && usage.groups.length === 0) {
    return <EmptyState title={U.usage.empty} />
  }

  const person = usage.people.find((row) => row.user_id === personId) ?? usage.people[0]
  const group = usage.groups.find((row) => row.group_id === groupId) ?? usage.groups[0]
  const totalCost = usage.totals.cost_usd
  const notUsed = usage.totals.granted_people - usage.totals.active_people

  const nameButton = (name: string, selected: boolean, onSelect: () => void) => (
    <button type="button" className="usage-name" aria-current={selected || undefined} onClick={onSelect}>
      {name}
    </button>
  )

  const personColumnsList: DataColumn<AssistantPersonRow>[] = [
    {
      key: 'name',
      header: U.usage.person,
      render: (row) => nameButton(row.name, row.user_id === person?.user_id, () => setPersonId(row.user_id)),
    },
    { key: 'groups', header: U.usage.groups, render: (row) => row.groups.join(', ') || '—' },
    { key: 'answers', header: U.usage.answers, className: 'num', render: (row) => units(row.answers) },
    { key: 'spent', header: U.usage.spent, className: 'num', render: (row) => money(row.cost_usd) },
    { key: 'share', header: U.usage.share, render: (row) => <ShareBar percent={percentOf(row.cost_usd, totalCost)} /> },
    {
      key: 'today',
      header: U.usage.usedToday,
      render: (row) => (
        <UsageBar value={row.units_today} limit={usage.daily_limit_units} label={`${row.name}: ${U.usage.usedToday.toLowerCase()}`} />
      ),
    },
    {
      key: 'limit',
      header: U.usage.limitReached,
      className: 'num',
      render: (row) => (row.limit_hits === 0 ? U.usage.never : U.usage.timesReached(row.limit_hits)),
    },
    { key: 'last', header: U.usage.lastAnswer, render: (row) => <Time iso={row.last_at} /> },
  ]

  const groupColumnsList: DataColumn<AssistantGroupRow>[] = [
    {
      key: 'name',
      header: U.usage.group,
      render: (row) => nameButton(row.name, row.group_id === group?.group_id, () => setGroupId(row.group_id)),
    },
    { key: 'using', header: U.usage.usingIt, className: 'num', render: (row) => U.usage.activeOf(row.active, row.members) },
    { key: 'answers', header: U.usage.answers, className: 'num', render: (row) => units(row.answers) },
    { key: 'spent', header: U.usage.spent, className: 'num', render: (row) => money(row.cost_usd) },
    { key: 'share', header: U.usage.shareOfSpend, render: (row) => <ShareBar percent={percentOf(row.cost_usd, totalCost)} /> },
    {
      key: 'per',
      header: U.usage.perActivePerson,
      className: 'num',
      render: (row) => money(row.active > 0 ? row.cost_usd / row.active : 0),
    },
    {
      key: 'limit',
      header: U.usage.limitReached,
      className: 'num',
      render: (row) => (row.limit_hits === 0 ? U.usage.never : U.usage.timesReached(row.limit_hits)),
    },
    { key: 'top', header: U.usage.asksMostAbout, render: (row) => (row.top_task === '' ? '—' : U.tasks[row.top_task]) },
  ]

  return (
    <div className="usage-tab">
      <Segmented
        label={U.usage.show}
        value={view}
        onChange={(value) => setView(value === 'groups' ? 'groups' : 'people')}
        options={[
          { value: 'people', label: U.usage.byPerson },
          { value: 'groups', label: U.usage.byGroup },
        ]}
      />
      {view === 'people' && person && (
        <>
          <DetailPanel
            view="people"
            subject={{ id: person.user_id, name: person.name, answers: person.answers, cost_usd: person.cost_usd, limit_hits: person.limit_hits, sub: person.email }}
            usage={usage}
            period={period}
            onOpenActivity={onOpenActivity}
            onOpenSettings={onOpenSettings}
          />
          <DataTable
            label={U.usage.person}
            columns={personColumnsList}
            rows={usage.people}
            rowKey={(row) => row.user_id}
            rowKind={(row) => (row.user_id === person.user_id ? 'selected' : undefined)}
            minWidth={880}
            empty={null}
          />
          {notUsed > 0 && <p className="usage-note">{U.usage.notUsed(notUsed)}</p>}
        </>
      )}
      {view === 'groups' && group && (
        <>
          <DetailPanel
            view="groups"
            subject={{ id: group.group_id, name: group.name, answers: group.answers, cost_usd: group.cost_usd, limit_hits: group.limit_hits, sub: U.usage.activeOf(group.active, group.members) }}
            usage={usage}
            period={period}
            onOpenActivity={onOpenActivity}
            onOpenSettings={onOpenSettings}
          />
          <DataTable
            label={U.usage.group}
            columns={groupColumnsList}
            rows={usage.groups}
            rowKey={(row) => row.group_id}
            rowKind={(row) => (row.group_id === group.group_id ? 'selected' : undefined)}
            minWidth={880}
            empty={null}
          />
          <p className="usage-note">{U.usage.groupsNote}</p>
        </>
      )}
    </div>
  )
}
