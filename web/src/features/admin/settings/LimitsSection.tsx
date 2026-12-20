import type { AssistantSettings } from '../../../api/types'
import { Card, Field, Meter, TextInput, type TextInputProps } from '../../../ui'
import { S } from '../../assistant/strings'
import { count, usd } from './format'
import type { SectionProps } from './types'

/** A number field with a dollar sign inside it. Field passes its id and aria attributes to this, which gives them to the input. */
function MoneyInput(props: TextInputProps) {
  return (
    <span className="settings-money">
      <span aria-hidden="true">$</span>
      <TextInput {...props} />
    </span>
  )
}

export function LimitsSection({ view, draft, problems, update, usage }: SectionProps) {
  const setBudget = (field: keyof AssistantSettings['budget'], value: string) =>
    update((current) => ({ ...current, budget: { ...current.budget, [field]: Number(value) } }))

  const { monthly_usd: cap, daily_units: daily } = draft.budget
  const used = view.month_used_usd
  const projected = usage?.projected_usd ?? null

  const dailyHints: string[] = [S.admin.unitsADay]
  const perAnswer = usage?.totals.units_per_answer ?? 0
  if (perAnswer > 0) dailyHints.push(S.settings.aboutAnswers(Math.floor(daily / perAnswer)))
  if (usage) {
    dailyHints.push(S.settings.reachedTimes(usage.people.reduce((sum, person) => sum + person.limit_hits, 0)))
  }
  const turnHints: string[] = [S.admin.unitsAnAnswer]
  if (usage && usage.totals.max_units_answer > 0) turnHints.push(S.settings.longestSoFar(count(usage.totals.max_units_answer)))

  return (
    <Card className="settings-card settings-card-roomy">
      <div>
        <h2 className="settings-h2">{S.settings.limitsTitle}</h2>
        <p className="settings-sub">{S.settings.limitsNote}</p>
      </div>
      <div className="settings-cap">
        <Field label={S.admin.monthlyCap} error={problems['monthly-cap']} className="settings-cap-field">
          <MoneyInput type="number" step="any" value={cap} onChange={(event) => setBudget('monthly_usd', event.target.value)} />
        </Field>
        <div className="settings-cap-meter">
          {cap > 0 && <Meter label={S.settings.monthBudget} value={used} max={cap} />}
          <p className="settings-sub">
            {cap <= 0 || projected === null ? S.settings.usedOnly(usd(used)) : S.settings.usedProjected(usd(used), usd(projected))}
          </p>
        </div>
      </div>
      <div className="settings-grid">
        <Field label={S.admin.perPersonPerDay} hint={dailyHints.join(' · ')} error={problems['daily-units']}>
          <TextInput type="number" value={daily} onChange={(event) => setBudget('daily_units', event.target.value)} />
        </Field>
        <Field label={S.admin.perAnswer} hint={turnHints.join(' · ')} error={problems['turn-units']}>
          <TextInput type="number" value={draft.budget.turn_units} onChange={(event) => setBudget('turn_units', event.target.value)} />
        </Field>
      </div>
    </Card>
  )
}
