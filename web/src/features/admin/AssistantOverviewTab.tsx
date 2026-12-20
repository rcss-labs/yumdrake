import { useId } from 'react'
import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'
import type { AssistantOutcome, AssistantUsageView } from '../../api/types'
import { BarChart, Card, Donut, EmptyState, Gauge, Meter, Sparkline, StackedBar, StatTile } from '../../ui'
import type { BarChartDay, DonutSegment } from '../../ui'
import type { OverviewTabProps } from './assistantTabs'
import { count, dayLabels, modelName, money, moneyFine, percentOf, share } from './assistantFormat'
import { SeatDots, ShareBar, SkeletonCard } from './assistantParts'
import { U } from './assistantUsageStrings'
import './assistant-parts.css'
import './assistant-overview.css'

const seconds = (value: number) => (value < 10 ? `${value.toFixed(1)} s` : `${Math.round(value)} s`)

const outcomeColors: Record<AssistantOutcome, string> = {
  done: 'var(--ok)',
  error: 'var(--bad)',
  cancelled: 'var(--mute)',
  budget: 'var(--wait)',
  timeout: 'var(--ink)',
  open: 'var(--run)',
}
const outcomeOrder: AssistantOutcome[] = ['done', 'error', 'cancelled', 'budget', 'timeout', 'open']
const slotColors = { deep: 'var(--accent)', fast: 'var(--accent-2)' }

const spentSeries = [{ key: 'spent', label: U.overview.spentSeries, color: 'var(--accent)' }]

const isMonth = (usage: AssistantUsageView) => usage.period.key === 'this_month' || usage.period.key === 'last_month'

/** The cap spread evenly over the days of the month the period covers; null for a period that is not a month. */
function evenPacePerDay(usage: AssistantUsageView): number | null {
  if (!isMonth(usage)) return null
  const [year, month] = usage.period.from.split('-').map(Number)
  if (!year || !month || usage.monthly_cap_usd <= 0) return null
  return usage.monthly_cap_usd / new Date(Date.UTC(year, month, 0)).getUTCDate()
}

/**
 * Answers a day on average. The days list runs to the end of a running month, so this month counts up to its last
 * day with answers; any other period counts every day it covers.
 */
function answersPerDay(usage: AssistantUsageView): number {
  let days = usage.days.length
  if (usage.period.key === 'this_month') {
    const last = usage.days.map((day) => day.answers).findLastIndex((answers) => answers > 0)
    days = last + 1
  }
  return days > 0 ? usage.totals.answers / days : 0
}

interface SlotFigures {
  answers: number
  costUsd: number
}

function bySlot(usage: AssistantUsageView): Record<'fast' | 'deep', SlotFigures> {
  const figures = { fast: { answers: 0, costUsd: 0 }, deep: { answers: 0, costUsd: 0 } }
  for (const row of usage.models) {
    figures[row.slot].answers += row.answers
    figures[row.slot].costUsd += row.cost_usd
  }
  return figures
}

function Panel({ title, children, className }: { title: string; children: ReactNode; className?: string }) {
  const headingId = useId()
  return (
    <Card className={`aov-card ${className ?? ''}`.trim()} role="region" aria-labelledby={headingId}>
      <h2 id={headingId} className="aov-h2">
        {title}
      </h2>
      {children}
    </Card>
  )
}

function SpentTile({ usage }: { usage: AssistantUsageView }) {
  // The cap is a monthly figure: against a 7 or 30 day spend it would mislead, and 0 means there is none.
  const showCap = usage.monthly_cap_usd > 0 && isMonth(usage)
  const projected = usage.projected_usd === null ? null : money(usage.projected_usd)
  let note: string | null = null
  if (showCap) note = U.overview.capProgress(percentOf(usage.totals.cost_usd, usage.monthly_cap_usd), money(usage.monthly_cap_usd), projected)
  else if (projected !== null) note = U.overview.paceNoCap(projected)
  return (
    <StatTile
      label={U.overview.spent}
      value={money(usage.totals.cost_usd)}
      comparison={
        <>
          {showCap && <Meter className="aov-tile-meter" label={U.overview.spentMeter} value={usage.totals.cost_usd} max={usage.monthly_cap_usd} />}
          {note !== null && <div>{note}</div>}
        </>
      }
    />
  )
}

function CostPerAnswerTile({ usage }: { usage: AssistantUsageView }) {
  const slots = bySlot(usage)
  const perAnswer = (slot: SlotFigures) => (slot.answers > 0 ? moneyFine(slot.costUsd / slot.answers) : null)
  const costs = slots.fast.costUsd + slots.deep.costUsd
  return (
    <StatTile
      label={U.overview.costPerAnswer}
      value={moneyFine(usage.totals.cost_per_answer_usd)}
      comparison={
        <>
          {costs > 0 && (
            <StackedBar
              className="aov-tile-bar"
              segments={[
                { key: 'fast', label: U.overview.slotFast, value: slots.fast.costUsd, color: slotColors.fast },
                { key: 'deep', label: U.overview.slotDeep, value: slots.deep.costUsd, color: slotColors.deep },
              ]}
            />
          )}
          {usage.models.length > 0 && <div>{U.overview.costSplit(perAnswer(slots.fast), perAnswer(slots.deep))}</div>}
          <div>{U.overview.unitsOnAverage(count(Math.round(usage.totals.units_per_answer)))}</div>
        </>
      }
    />
  )
}

function AnswerTimeTile({ usage }: { usage: AssistantUsageView }) {
  const { median_seconds: median, p90_seconds: p90 } = usage.totals
  // Decorative: the p90 sits at half the track, the median at its share of that.
  const scale = p90 > 0 ? p90 * 2 : 1
  return (
    <StatTile
      label={U.overview.answerTime}
      value={seconds(median)}
      comparison={
        <>
          <div className="aov-range" aria-hidden="true">
            <span className="aov-range-p90" style={{ width: `${Math.min(100, (p90 / scale) * 100)}%` }} />
            <span className="aov-range-median" style={{ width: `${Math.min(100, (median / scale) * 100)}%` }} />
          </div>
          <div>{U.overview.answerTimeNote(seconds(p90))}</div>
        </>
      }
    />
  )
}

function BudgetCard({ usage }: { usage: AssistantUsageView }) {
  const spent = usage.totals.cost_usd
  const cap = usage.monthly_cap_usd
  const projected = usage.projected_usd
  return (
    <Panel title={U.overview.budget} className="aov-budget">
      <Gauge label={U.overview.budget} spent={spent} projected={projected ?? spent} max={cap} size={220}>
        <div className="aov-gauge-value">{money(spent)}</div>
        <div className="aov-sub">{U.overview.ofAmount(money(cap))}</div>
      </Gauge>
      <dl className="aov-budget-rows">
        <div>
          <dt>
            <span className="aov-dot" style={{ background: 'var(--accent)' }} aria-hidden="true" />
            {U.overview.budgetSpent}
          </dt>
          <dd className="num">{money(spent)}</dd>
        </div>
        {projected !== null && (
          <div>
            <dt>
              <span className="aov-dot" style={{ background: 'var(--accent-3)' }} aria-hidden="true" />
              {U.overview.budgetProjected}
            </dt>
            <dd className="num">{money(projected)}</dd>
          </div>
        )}
        <div className="aov-muted">
          <dt>{U.overview.budgetLeft}</dt>
          <dd className="num">{money(Math.max(cap - spent, 0))}</dd>
        </div>
      </dl>
    </Panel>
  )
}

function OverviewSkeleton() {
  return (
    <div className="aov" aria-busy="true">
      <span className="ui-visually-hidden" role="status">
        {U.overview.loading}
      </span>
      <div className="aov-tiles">
        {Array.from({ length: 5 }, (_, index) => (
          <SkeletonCard key={index} className="aov-skeleton-tile" />
        ))}
      </div>
      <div className="aov-row aov-row-chart">
        <SkeletonCard className="aov-skeleton-chart" />
        <SkeletonCard className="aov-skeleton-chart" />
      </div>
      <div className="aov-row">
        {Array.from({ length: 3 }, (_, index) => (
          <SkeletonCard key={index} className="aov-skeleton-panel" />
        ))}
      </div>
      <div className="aov-row aov-row-wide">
        {Array.from({ length: 2 }, (_, index) => (
          <SkeletonCard key={index} className="aov-skeleton-panel" />
        ))}
      </div>
    </div>
  )
}

export function AssistantOverviewTab({ usage, onOpenActivity }: OverviewTabProps) {
  if (usage === undefined) return <OverviewSkeleton />
  const { totals } = usage
  if (totals.answers === 0) return <EmptyState title={U.overview.empty} />

  const pace = evenPacePerDay(usage)
  const chartDays: BarChartDay[] = usage.days.map((day) => ({
    ...dayLabels(day.day),
    values: [{ key: 'spent', value: day.cost_usd }],
  }))
  const showBudget = usage.monthly_cap_usd > 0 && isMonth(usage)
  const outcomes = outcomeOrder.filter((outcome) => outcome !== 'open' || usage.outcomes.open > 0)
  const outcomeSegments: DonutSegment[] = outcomes.map((outcome) => ({
    key: outcome,
    label: U.outcomes[outcome],
    value: usage.outcomes[outcome],
    color: outcomeColors[outcome],
    onSelect: () => onOpenActivity({ outcome }),
  }))
  const modelTotal = usage.models.reduce((sum, row) => sum + row.cost_usd, 0)
  const modelSegments: DonutSegment[] = usage.models.map((row) => ({
    key: `${row.slot}-${row.model}`,
    label: U.overview.modelLabel(row.slot === 'deep' ? U.overview.slotDeep : U.overview.slotFast, modelName(row.model), count(row.answers)),
    value: row.cost_usd,
    color: slotColors[row.slot],
  }))
  const offered = usage.cards.reduce((sum, card) => sum + card.suggested, 0)
  const opened = usage.cards.reduce((sum, card) => sum + card.opened, 0)
  const confirmed = usage.cards.reduce((sum, card) => sum + card.used, 0)
  const funnel = [
    { key: 'offered', label: U.overview.funnelOffered, value: offered, color: 'var(--accent-3)' },
    { key: 'opened', label: U.overview.funnelOpened, value: opened, color: 'var(--accent-2)' },
    { key: 'confirmed', label: U.overview.funnelConfirmed, value: confirmed, color: 'var(--accent)' },
  ]
  const reads = [
    { key: 'logs', label: U.overview.readLogs, value: usage.reads.logs, color: 'var(--accent)' },
    { key: 'runs', label: U.overview.readRuns, value: usage.reads.runs, color: 'var(--accent-2)' },
    { key: 'definitions', label: U.overview.readDefinitions, value: usage.reads.definitions, color: 'var(--accent-3)' },
    { key: 'other', label: U.overview.readOther, value: usage.reads.other, color: 'var(--mute)' },
  ].filter((row) => row.key !== 'other' || row.value > 0)

  return (
    <div className="aov">
      <section className="aov-tiles" aria-label={U.overview.summary}>
        <SpentTile usage={usage} />
        <StatTile
          label={U.overview.answers}
          value={count(totals.answers)}
          comparison={
            <>
              <Sparkline className="aov-spark" values={usage.days.map((day) => day.answers)} />
              <div>{U.overview.answersNote(percentOf(totals.finished, totals.answers), count(answersPerDay(usage)))}</div>
            </>
          }
        />
        <StatTile
          label={U.overview.activePeople}
          value={
            <>
              {count(totals.active_people)} <span className="aov-of">{U.overview.ofGranted(totals.granted_people)}</span>
            </>
          }
          comparison={
            <>
              <SeatDots filled={totals.active_people} total={totals.granted_people} />
              <div>{U.overview.withUseAssistant}</div>
            </>
          }
        />
        <CostPerAnswerTile usage={usage} />
        <AnswerTimeTile usage={usage} />
      </section>

      <div className={showBudget ? 'aov-row aov-row-chart' : 'aov-row aov-row-full'}>
        <Panel title={U.overview.spendPerDay}>
          <BarChart
            caption={U.overview.spendPerDay}
            days={chartDays}
            series={spentSeries}
            height={180}
            formatValue={money}
            emptyText={U.overview.noSpend}
            reference={pace === null ? undefined : { value: pace, label: `${U.overview.paceSeries}: ${money(pace)} a day` }}
          />
        </Panel>
        {showBudget && <BudgetCard usage={usage} />}
      </div>

      <div className="aov-row">
        <Panel title={U.overview.whatPeopleAsk}>
          <ul className="aov-bars">
            {usage.tasks.map((task) => (
              <li key={task.task}>
                <div className="aov-bar-top">
                  <span>{U.tasks[task.task]}</span>
                  <span className="num">{`${count(task.answers)} · ${money(task.cost_usd)} · ${percentOf(task.answers, totals.answers)}%`}</span>
                </div>
                <ShareBar percent={percentOf(task.answers, totals.answers)} />
              </li>
            ))}
          </ul>
        </Panel>

        <Panel title={U.overview.howAnswersEnded}>
          <Donut
            segments={outcomeSegments}
            label={U.overview.howAnswersEnded}
            formatValue={(value) => `${count(value)} · ${share(value, totals.answers)}`}
          />
          <p className="aov-hint">{U.overview.outcomeHint}</p>
        </Panel>

        {usage.models.length > 0 && (
          <Panel title={U.overview.spendByModel} className="aov-models">
            <Donut
              segments={modelSegments}
              label={U.overview.spendByModel}
              formatValue={(value) => `${money(value)} · ${percentOf(value, modelTotal)}%`}
            />
          </Panel>
        )}
      </div>

      <div className="aov-row aov-row-wide">
        <Panel title={U.overview.suggestedActions}>
          <p className="aov-lead">{U.overview.funnelLead}</p>
          <ul className="aov-funnel">
            {funnel.map((step) => (
              <li key={step.key}>
                <span>{step.label}</span>
                <ShareBar percent={percentOf(step.value, offered)} color={step.color} />
                <span className="num">{count(step.value)}</span>
              </li>
            ))}
          </ul>
          <ul className="aov-kinds">
            {usage.cards.map((card) => (
              <li key={card.kind}>
                <span>{U.cards[card.kind]}</span>
                <span className="num">{U.overview.cardUsed(count(card.used), count(card.suggested))}</span>
              </li>
            ))}
          </ul>
        </Panel>

        <Panel title={U.overview.whatItRead}>
          <p className="aov-lead">{U.overview.readsTotal(count(usage.reads.total))}</p>
          <StackedBar
            className="aov-reads-bar"
            segments={reads.map((row) => ({ key: row.key, label: row.label, value: row.value, color: row.color }))}
          />
          <ul className="aov-reads">
            {reads.map((row) => (
              <li key={row.key}>
                <span>
                  <span className="aov-dot" style={{ background: row.color }} aria-hidden="true" />
                  {row.label}
                </span>
                <span className="num">{count(row.value)}</span>
              </li>
            ))}
          </ul>
          <Link className="aov-link" to="/admin/audit">
            {U.overview.openAudit}
          </Link>
        </Panel>
      </div>
    </div>
  )
}
