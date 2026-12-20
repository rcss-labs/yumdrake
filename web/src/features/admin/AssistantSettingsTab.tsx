import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { AssistantAdminView, AssistantSettings } from '../../api/types'
import { Button, Checkbox, ErrorState, Field, Loading, Note, Select, TextInput } from '../../ui'
import { S } from '../assistant/strings'
import { useAssistantAdmin, useSaveAssistantSettings, useTestAssistant } from '../assistant/queries'
import { AssistantPolicyTable } from './AssistantPolicyTable'
import { BEDROCK_MODELS, formProblems } from './assistantForm'

type Provider = AssistantSettings['provider']
type KeyProvider = 'anthropic' | 'openai' | 'gemini'

const KEY_PROVIDER_LABELS: Record<KeyProvider, string> = {
  anthropic: S.admin.providerAnthropic,
  openai: S.admin.providerOpenAI,
  gemini: S.admin.providerGemini,
}

const isKeyProvider = (provider: Provider): provider is KeyProvider => provider in KEY_PROVIDER_LABELS

/** The credential the test and the stored settings use for the chosen provider. */
function credentialOf(settings: AssistantSettings): Record<string, string> {
  if (settings.provider === 'bedrock') {
    return { region: settings.providers.bedrock.region }
  }
  if (isKeyProvider(settings.provider)) {
    return { key_secret: settings.providers[settings.provider].key_secret }
  }
  return {}
}

function AssistantForm({ view }: { view: AssistantAdminView }) {
  const [draft, setDraft] = useState<AssistantSettings>(view.settings)
  const save = useSaveAssistantSettings()
  const test = useTestAssistant()
  const problems = formProblems(draft, view)
  const blocked = Object.keys(problems).length > 0
  const provider = draft.provider

  const setProvider = (next: Provider) =>
    setDraft((current) => {
      if (!isKeyProvider(next) || current.providers[next].key_secret !== '') {
        return { ...current, provider: next }
      }
      return {
        ...current,
        provider: next,
        providers: { ...current.providers, [next]: { key_secret: view.secrets_prefix } },
      }
    })

  const setBudget = (field: keyof AssistantSettings['budget'], value: string) =>
    setDraft((current) => ({ ...current, budget: { ...current.budget, [field]: Number(value) } }))

  const setCredential = (value: string) =>
    setDraft((current) =>
      current.provider === 'bedrock'
        ? { ...current, providers: { ...current.providers, bedrock: { region: value } } }
        : isKeyProvider(current.provider)
          ? { ...current, providers: { ...current.providers, [current.provider]: { key_secret: value } } }
          : current,
    )

  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (blocked) {
      return
    }
    save.reset()
    save.mutate(draft)
  }

  const runTest = () => {
    test.reset()
    test.mutate({ provider, model: draft.models.deep, config: credentialOf(draft) })
  }

  const credentialField = () => {
    if (provider === 'bedrock') {
      return (
        <Field label={S.admin.regionLabel} error={problems.credential}>
          <TextInput value={draft.providers.bedrock.region} onChange={(event) => setCredential(event.target.value)} />
        </Field>
      )
    }
    if (!isKeyProvider(provider)) {
      return null
    }
    if (view.env_keys.includes(provider)) {
      return <p>{S.admin.setInEnvironment}</p>
    }
    return (
      <Field label={S.admin.secretNameLabel} error={problems.credential}>
        <TextInput value={draft.providers[provider].key_secret} onChange={(event) => setCredential(event.target.value)} />
      </Field>
    )
  }

  const bedrockOptions = BEDROCK_MODELS.some((model) => model.id === draft.models.deep)
    ? BEDROCK_MODELS
    : [...BEDROCK_MODELS, { id: draft.models.deep, label: draft.models.deep }]

  const modelField = (slot: 'fast' | 'deep', label: string) => {
    const id = `models-${slot}`
    if (provider !== 'bedrock') {
      return (
        <Field label={label} error={problems[id]}>
          <TextInput value={draft.models[slot]} onChange={(event) => setDraft((current) => ({ ...current, models: { ...current.models, [slot]: event.target.value } }))} />
        </Field>
      )
    }
    const options = bedrockOptions.some((model) => model.id === draft.models[slot])
      ? bedrockOptions
      : [...bedrockOptions, { id: draft.models[slot], label: draft.models[slot] }]
    return (
      <Field label={label} error={problems[id]}>
        <Select value={draft.models[slot]} onChange={(event) => setDraft((current) => ({ ...current, models: { ...current.models, [slot]: event.target.value } }))}>
          {options.map((model) => (
            <option key={model.id} value={model.id}>
              {model.label}
            </option>
          ))}
        </Select>
      </Field>
    )
  }

  // What a model costs is looked up by the server; the form only shows it, for the models as saved.
  const priceSummary = (slot: 'fast' | 'deep', label: string) => {
    const price = view.prices[slot]
    const source = S.admin.priceSource(price.source, price.rate)
    const checked = price.fetched_at ? S.admin.priceChecked(new Date(price.fetched_at).toLocaleString()) : ''
    return (
      <div className="assistant-price">
        <strong>{label}</strong>
        {price.state === 'missing' ? (
          <p>
            {S.admin.priceMissing}
            {price.error !== '' && <> ({price.error})</>}
          </p>
        ) : price.state === 'free' ? (
          <p>{S.admin.priceFree}</p>
        ) : (
          <p>
            {S.admin.priceLine(price)}
            {[source, checked].filter((part) => part !== '').length > 0 && <> ({[source, checked].filter((part) => part !== '').join(', ')})</>}
          </p>
        )}
        {price.state === 'stale' && <p>{S.admin.priceStale}</p>}
      </div>
    )
  }

  const testResult = test.data
  return (
    <form className="assistant-form" onSubmit={submit} noValidate>
      <Checkbox label={S.admin.enabled} checked={draft.enabled} onChange={(event) => setDraft((current) => ({ ...current, enabled: event.target.checked }))} />

      <fieldset className="assistant-radios">
        <legend>{S.admin.provider}</legend>
        <label>
          <input type="radio" name="assistant-provider" checked={provider === 'bedrock'} onChange={() => setProvider('bedrock')} />
          {S.admin.providerBedrock}
        </label>
        <label>
          <input type="radio" name="assistant-provider" checked={provider === 'anthropic'} onChange={() => setProvider('anthropic')} />
          {S.admin.providerAnthropic}
        </label>
        <label>
          <input type="radio" name="assistant-provider" checked={provider === 'openai'} onChange={() => setProvider('openai')} />
          {S.admin.providerOpenAI}
        </label>
        <label>
          <input type="radio" name="assistant-provider" checked={provider === 'gemini'} onChange={() => setProvider('gemini')} />
          {S.admin.providerGemini}
        </label>
        {view.settings.provider === 'fake' && (
          <label>
            <input type="radio" name="assistant-provider" checked={provider === 'fake'} onChange={() => setProvider('fake')} />
            {S.admin.providerFake}
          </label>
        )}
      </fieldset>

      {credentialField()}

      <fieldset>
        <legend>{S.admin.modelsPerTask}</legend>
        {modelField('fast', S.admin.summariesAndChat)}
        {modelField('deep', S.admin.rootCauseAndJobs)}
        {provider === 'bedrock' && <p>{S.admin.bedrockModelsNote}</p>}
      </fieldset>

      <fieldset>
        <legend>{S.admin.pricesPerMillion}</legend>
        <div className="assistant-prices">
          {priceSummary('fast', S.admin.summariesAndChat)}
          {priceSummary('deep', S.admin.rootCauseAndJobs)}
        </div>
        <p>{S.admin.pricesNote}</p>
      </fieldset>

      <fieldset className="assistant-radios">
        <legend>{S.admin.accessCeiling}</legend>
        <label>
          <input type="radio" name="assistant-level" checked={draft.level === 'explain'} onChange={() => setDraft((current) => ({ ...current, level: 'explain' }))} />
          {S.admin.readAndExplain}
        </label>
        <label>
          <input type="radio" name="assistant-level" checked={draft.level === 'suggest'} onChange={() => setDraft((current) => ({ ...current, level: 'suggest' }))} />
          {S.admin.suggestActions}
        </label>
      </fieldset>

      <fieldset>
        <legend>{S.admin.dataPolicyByLabel}</legend>
        <AssistantPolicyTable
          labels={view.labels}
          policy={draft.policy}
          provider={provider}
          onChange={(policy) => setDraft((current) => ({ ...current, policy }))}
        />
      </fieldset>

      <fieldset>
        <legend>{S.admin.budget}</legend>
        <Field label={S.admin.monthlyCap} hint={`${S.admin.usedThisMonth}: $${view.month_used_usd.toFixed(2)}`} error={problems['monthly-cap']}>
          <TextInput type="number" step="any" value={draft.budget.monthly_usd} onChange={(event) => setBudget('monthly_usd', event.target.value)} />
        </Field>
        <Field label={S.admin.perPersonPerDay} hint={S.admin.unitsADay} error={problems['daily-units']}>
          <TextInput type="number" value={draft.budget.daily_units} onChange={(event) => setBudget('daily_units', event.target.value)} />
        </Field>
        <Field label={S.admin.perAnswer} hint={S.admin.unitsAnAnswer} error={problems['turn-units']}>
          <TextInput type="number" value={draft.budget.turn_units} onChange={(event) => setBudget('turn_units', event.target.value)} />
        </Field>
      </fieldset>

      <div className="assistant-actions">
        <Button onClick={runTest} loading={test.isPending}>
          {S.admin.test}
        </Button>
        <Button type="submit" variant="primary" disabled={blocked} loading={save.isPending}>
          {S.admin.save}
        </Button>
      </div>

      {testResult && (
        <p className="assistant-result" role="status">
          <strong>{testResult.ok ? S.admin.testOk : S.admin.testFailed}</strong>
          <span>{testResult.ok ? testResult.reply : testResult.error}</span>
        </p>
      )}
      {test.error && <Note tone="error">{errorMessage(test.error)}</Note>}
      {save.isSuccess && <p role="status">{S.admin.saved}</p>}
      {save.error && <Note tone="error">{errorMessage(save.error)}</Note>}
    </form>
  )
}

export function AssistantSettingsTab() {
  const view = useAssistantAdmin()
  return (
    <>
      {view.isPending && <Loading />}
      {view.error && <ErrorState error={view.error} onRetry={() => void view.refetch()} />}
      {view.data && <AssistantForm view={view.data} />}
    </>
  )
}
