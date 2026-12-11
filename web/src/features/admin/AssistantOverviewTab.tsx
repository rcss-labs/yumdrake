import { useId } from 'react'
import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'
import type { AssistantOutcome, AssistantUsageView } from '../../api/types'
import { BarChart, Card, EmptyState, StatTile } from '../../ui'
import type { BarChartDay } from '../../ui'
import type { OverviewTabProps } from './assistantTabs'
import { U } from './assistantUsageStrings'
import './assistant-overview.css'

const count = (value: number) => value.toLocaleString('en-US')
const money = (value: number) => `$${value.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`
const cap = (value: number) => (Number.isInteger(value) ? `$${count(value)}` : money(value))
/** Whole percent of `part` in `whole`; 0 when there is no whole. */
const percent = (part: number, whole: number) => (whole > 0 ? Math.round((part / whole) * 100) : 0)
/** One decimal, none when whole: "92.4%", "3%". */
const share = (part: number, whole: number) => `${whole > 0 ? Math.round((part / whole) * 1000) / 10 : 0}%`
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

const spentSeries = [{ key: 'spent', label: U.overview.spentSeries, color: 'var(--accent)' }]

/** "Dec 9" and "9 December 2026" from "2026-12-09", read as that calendar day in any time zone. */
function dayLabels(date: string): { label: string; title: string } {
  const parsed = new Date(`${date}T00:00:00Z`)
  if (Number.isNaN(parsed.getTime())) return { label: date, title: date }
  const format = (options: Intl.DateTimeFormatOptions) => parsed.toLocaleDateString('en-GB', { ...options, timeZone: 'UTC' })
  return { label: format({ day: 'numeric', month: 'short' }), title: format({ day: 'numeric', month: 'long', year: 'numeric' }) }
}

/** The cap spread evenly over the days of the month the period covers; null for a period that is not a month. */
function evenPacePerDay(usage: AssistantUsageView): number | null {
  if (usage.period.key !== 'this_month' && usage.period.key !== 'last_month') return null
  const [year, month] = usage.period.from.split('-').map(Number)
  if (!year || !month || usage.monthly_cap_usd <= 0) return null
  return usage.monthly_cap_usd / new Date(Date.UTC(year, month, 0)).getUTCDate()
}

function Panel({ title, children }: { title: string; children: ReactNode }) {
  const headingId = useId()
  return (
    <Card className="aov-panel" role="region" aria-labelledby={headingId}>
      <h2 id={headingId}>{title}</h2>
      {children}
    </Card>
  )
}

function SpentTile({ usage }: { usage: AssistantUsageView }) {
  const spentPercent = Math.min(100, usage.monthly_cap_usd > 0 ? (usage.totals.cost_usd / usage.monthly_cap_usd) * 100 : 0)
  const projectedPercent =
    usage.projected_usd === null || usage.monthly_cap_usd <= 0 ? 0 : Math.min(100 - spentPercent, ((usage.projected_usd - usage.totals.cost_usd) / usage.monthly_cap_usd) * 100)
  return (
    <div className="aov-tile-wide">
      <StatTile
        label={U.overview.spent}
        value={
          <>
            {money(usage.totals.cost_usd)} <span className="aov-of">{U.overview.ofCap(cap(usage.monthly_cap_usd))}</span>
          </>
        }
        comparison={
          <>
            <div className="aov-meter" aria-hidden="true">
              <div className="aov-meter-spent" style={{ width: `${spentPercent}%` }} />
              {projectedPercent > 0 && <div className="aov-meter-projected" style={{ left: `${spentPercent}%`, width: `${projectedPercent}%` }} />}
            </div>
            {usage.projected_usd !== null && (
              <div>{U.overview.onPace(money(usage.projected_usd), percent(usage.projected_usd, usage.monthly_cap_usd))}</div>
            )}
          </>
        }
      />
    </div>
  )
}

export function AssistantOverviewTab({ usage }: OverviewTabProps) {
  const { totals } = usage
  if (totals.answers === 0) return <EmptyState title={U.overview.empty} />

  const pace = evenPacePerDay(usage)
  const chartDays: BarChartDay[] = usage.days.map((day) => ({
    ...dayLabels(day.day),
    values: [{ key: 'spent', value: day.cost_usd }],
  }))
  const largestTaskCost = Math.max(...usage.tasks.map((task) => task.cost_usd), 0)
  const outcomes = outcomeOrder.filter((outcome) => outcome !== 'open' || usage.outcomes.open > 0)
  const outcomeSummary = outcomes.map((outcome) => `${count(usage.outcomes[outcome])} ${U.outcomes[outcome].toLowerCase()}`).join(', ')
  const suggested = usage.cards.reduce((sum, card) => sum + card.suggested, 0)
  const used = usage.cards.reduce((sum, card) => sum + card.used, 0)
  const reads = [
    { key: 'logs', label: U.overview.readLogs, value: usage.reads.logs },
    { key: 'runs', label: U.overview.readRuns, value: usage.reads.runs },
    { key: 'definitions', label: U.overview.readDefinitions, value: usage.reads.definitions },
    { key: 'other', label: U.overview.readOther, value: usage.reads.other },
  ].filter((row) => row.key !== 'other' || row.value > 0)

  return (
    <div className="aov">
      <section className="aov-tiles" aria-label={U.overview.summary}>
        <SpentTile usage={usage} />
        <StatTile label={U.overview.answers} value={count(totals.answers)} comparison={U.overview.finishedPercent(percent(totals.finished, totals.answers))} />
        <StatTile
          label={U.overview.activePeople}
          value={
            <>
              {count(totals.active_people)} <span className="aov-of">{U.overview.ofGranted(totals.granted_people)}</span>
            </>
          }
          comparison={U.overview.withUseAssistant}
        />
        <StatTile
          label={U.overview.costPerAnswer}
          value={`$${totals.cost_per_answer_usd.toFixed(3)}`}
          comparison={U.overview.unitsOnAverage(count(Math.round(totals.units_per_answer)))}
        />
        <StatTile label={U.overview.answerTime} value={seconds(totals.median_seconds)} comparison={U.overview.answerTimeNote(seconds(totals.p90_seconds))} />
      </section>

      <Panel title={U.overview.spendPerDay}>
        {pace !== null && (
          <p className="aov-pace">
            <span className="aov-pace-swatch" aria-hidden="true" />
            {`${U.overview.paceSeries}: ${money(pace)} a day`}
          </p>
        )}
        <BarChart caption={U.overview.spendPerDay} days={chartDays} series={spentSeries} height={180} />
      </Panel>

      <div className="aov-grid">
        <Panel title={U.overview.whatPeopleAsk}>
          <ul className="aov-bars">
            {usage.tasks.map((task) => (
              <li key={task.task}>
                <div className="aov-bar-top">
                  <span>{U.tasks[task.task]}</span>
                  <span className="num">{`${count(task.answers)} · ${money(task.cost_usd)}`}</span>
                </div>
                <div className="aov-track" aria-hidden="true">
                  <div className="aov-fill" style={{ width: `${largestTaskCost > 0 ? (task.cost_usd / largestTaskCost) * 100 : 0}%` }} />
                </div>
              </li>
            ))}
          </ul>
        </Panel>

        <Panel title={U.overview.howAnswersEnded}>
          <div className="aov-stack" role="img" aria-label={outcomeSummary}>
            {outcomes.map((outcome) => (
              <div key={outcome} style={{ width: `${(usage.outcomes[outcome] / totals.answers) * 100}%`, background: outcomeColors[outcome] }} />
            ))}
          </div>
          <table className="aov-table">
            <tbody>
              {outcomes.map((outcome) => (
                <tr key={outcome}>
                  <td>
                    <span className="aov-dot" style={{ background: outcomeColors[outcome] }} aria-hidden="true" />
                    {U.outcomes[outcome]}
                  </td>
                  <td className="num">{count(usage.outcomes[outcome])}</td>
                  <td className="aov-share">{share(usage.outcomes[outcome], totals.answers)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Panel>

        <Panel title={U.overview.suggestedActions}>
          <p className="aov-lead">{U.overview.suggestionsUsed(used, suggested, percent(used, suggested))}</p>
          <ul className="aov-bars">
            {usage.cards.map((card) => (
              <li key={card.kind}>
                <div className="aov-bar-top">
                  <span>{U.cards[card.kind]}</span>
                  <span className="num">{`${count(card.used)} of ${count(card.suggested)}`}</span>
                </div>
                <div className="aov-track" aria-hidden="true">
                  <div className="aov-fill" style={{ width: `${percent(card.used, card.suggested)}%` }} />
                </div>
              </li>
            ))}
          </ul>
        </Panel>

        <Panel title={U.overview.whatItRead}>
          <p className="aov-lead">{U.overview.readsTotal(count(usage.reads.total))}</p>
          <table className="aov-table">
            <tbody>
              {reads.map((row) => (
                <tr key={row.key}>
                  <td>{row.label}</td>
                  <td className="num">{count(row.value)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <Link className="aov-link" to="/admin/audit">
            {U.overview.openAudit}
          </Link>
        </Panel>
      </div>
    </div>
  )
}
