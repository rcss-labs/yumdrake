import { errorMessage } from '../../../api/client'
import type { AssistantPriceSlot } from '../../../api/types'
import { BEDROCK_MODELS } from '../assistantForm'
import { Button, Card, Field, Note, Select, StatusPill, TextInput, Time, type StatusKey } from '../../../ui'
import { useRefreshAssistantPrices } from '../../assistant/queries'
import { S } from '../../assistant/strings'
import { knownTime, usd } from './format'
import type { SectionProps } from './types'

type Slot = 'fast' | 'deep'

const STATE_PILL: Record<AssistantPriceSlot['state'], StatusKey> = {
  live: 'succeeded',
  stale: 'waiting_approval',
  missing: 'failed',
  free: 'skipped',
}

function sourceText(price: AssistantPriceSlot): string {
  const source = S.settings.priceSources[price.source] ?? price.source
  const rate = S.settings.rates[price.rate]
  return rate ? `${source} · ${rate}` : source
}

function PriceReadout({ title, price, pending }: { title: string; price: AssistantPriceSlot; pending: boolean }) {
  const known = price.state === 'live' || price.state === 'stale' || price.state === 'free'
  const fetched = knownTime(price.fetched_at)
  return (
    <div role="group" aria-label={S.settings.priceGroup(title)} className="settings-price">
      <div className="settings-price-figures">
        <p className="settings-label">{S.settings.pricePerMillion}</p>
        {known ? (
          <p className="settings-price-row">
            <span className="num">
              {usd(price.in)} <span className="settings-sub">{S.settings.priceIn}</span>
            </span>
            <span className="num">
              {usd(price.out)} <span className="settings-sub">{S.settings.priceOut}</span>
            </span>
          </p>
        ) : (
          <p className="settings-price-row settings-sub">—</p>
        )}
      </div>
      <div className="settings-price-source">
        <StatusPill status={STATE_PILL[price.state]} label={S.settings.priceStates[price.state]} />
        <span className="settings-sub">{sourceText(price)}</span>
        <span className="settings-sub">
          {S.settings.checked} <Time iso={fetched} fallback={S.settings.never} />
        </span>
      </div>
      {pending && <p className="settings-sub">{S.settings.priceAfterSave}</p>}
      {price.state === 'stale' && <p className="settings-sub">{S.settings.priceStaleNote}</p>}
      {price.state === 'missing' && (
        <p className="settings-sub">
          {S.settings.priceMissingNote}
          {price.error !== '' && ` (${price.error})`}
        </p>
      )}
      {price.state === 'free' && <p className="settings-sub">{S.settings.priceFreeNote}</p>}
    </div>
  )
}

export function ModelsSection({ view, draft, problems, update }: SectionProps) {
  const refresh = useRefreshAssistantPrices()
  const bedrock = draft.provider === 'bedrock'

  const setModel = (slot: Slot, value: string) =>
    update((current) => ({ ...current, models: { ...current.models, [slot]: value } }))

  const modelField = (slot: Slot, label: string) => {
    const id = `models-${slot}`
    if (!bedrock) {
      return (
        <Field label={label} error={problems[id]}>
          <TextInput value={draft.models[slot]} onChange={(event) => setModel(slot, event.target.value)} />
        </Field>
      )
    }
    const options = BEDROCK_MODELS.some((model) => model.id === draft.models[slot])
      ? BEDROCK_MODELS
      : [...BEDROCK_MODELS, { id: draft.models[slot], label: draft.models[slot] }]
    return (
      <Field label={label} error={problems[id]}>
        <Select value={draft.models[slot]} onChange={(event) => setModel(slot, event.target.value)}>
          {options.map((model) => (
            <option key={model.id} value={model.id}>
              {model.label}
            </option>
          ))}
        </Select>
      </Field>
    )
  }

  const slotCard = (slot: Slot, title: string) => (
    <div className="settings-slot" key={slot}>
      {modelField(slot, title)}
      <PriceReadout title={title} price={view.prices[slot]} pending={view.prices[slot].model !== draft.models[slot]} />
    </div>
  )

  return (
    <Card className="settings-card">
      <div>
        <h2 className="settings-h2">{S.settings.modelsTitle}</h2>
        <p className="settings-sub">{S.settings.modelsNote}</p>
      </div>
      {slotCard('fast', S.admin.summariesAndChat)}
      {slotCard('deep', S.admin.rootCauseAndJobs)}
      {bedrock && <p className="settings-sub">{S.admin.bedrockModelsNote}</p>}
      <div className="settings-strip">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
          <path d="M3 12a9 9 0 0115.5-6.3L21 8M21 3v5h-5M21 12a9 9 0 01-15.5 6.3L3 16M3 21v-5h5" />
        </svg>
        <span className="settings-strip-text">{S.settings.pricesAuto}</span>
        <Button size="sm" onClick={() => refresh.mutate()} loading={refresh.isPending}>
          {S.settings.checkNow}
        </Button>
      </div>
      {refresh.error && <Note tone="error">{errorMessage(refresh.error)}</Note>}
    </Card>
  )
}
