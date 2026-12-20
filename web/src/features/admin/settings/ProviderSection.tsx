import { useState } from 'react'
import { errorMessage } from '../../../api/client'
import type { AssistantSettings } from '../../../api/types'
import { Button, Card, ChoiceCards, Field, Note, Switch, TextInput } from '../../../ui'
import { useTestAssistant } from '../../assistant/queries'
import { S } from '../../assistant/strings'
import type { SectionProps } from './types'

type Provider = AssistantSettings['provider']
export type KeyProvider = 'anthropic' | 'openai' | 'gemini'

const PROVIDER_TITLES: Record<Provider, string> = {
  bedrock: S.admin.providerBedrock,
  anthropic: S.admin.providerAnthropic,
  openai: S.admin.providerOpenAI,
  gemini: S.admin.providerGemini,
  fake: S.admin.providerFake,
}

export const isKeyProvider = (provider: Provider): provider is KeyProvider =>
  provider === 'anthropic' || provider === 'openai' || provider === 'gemini'

/** The credential the test and the stored settings use for the chosen provider. */
export function credentialOf(settings: AssistantSettings): Record<string, string> {
  if (settings.provider === 'bedrock') return { region: settings.providers.bedrock.region }
  if (isKeyProvider(settings.provider)) return { key_secret: settings.providers[settings.provider].key_secret }
  return {}
}

export const providerTitle = (provider: Provider) => PROVIDER_TITLES[provider]

export function ProviderSection({ view, draft, problems, update }: SectionProps) {
  const provider = draft.provider
  const test = useTestAssistant()
  const [seconds, setSeconds] = useState('')

  const setProvider = (next: Provider) =>
    update((current) => {
      if (!isKeyProvider(next) || current.providers[next].key_secret !== '') return { ...current, provider: next }
      return { ...current, provider: next, providers: { ...current.providers, [next]: { key_secret: view.secrets_prefix } } }
    })

  const setCredential = (value: string) =>
    update((current) => {
      if (current.provider === 'bedrock') return { ...current, providers: { ...current.providers, bedrock: { region: value } } }
      if (isKeyProvider(current.provider)) {
        return { ...current, providers: { ...current.providers, [current.provider]: { key_secret: value } } }
      }
      return current
    })

  const runTest = () => {
    const started = performance.now()
    test.reset()
    test.mutate(
      { provider, model: draft.models.deep, config: credentialOf(draft) },
      { onSettled: () => setSeconds(((performance.now() - started) / 1000).toFixed(1)) },
    )
  }

  const providers: Provider[] = ['bedrock', 'anthropic', 'openai', 'gemini']
  if (view.settings.provider === 'fake') providers.push('fake')

  const credentialField = () => {
    if (provider === 'bedrock') {
      return (
        <Field label={S.admin.regionLabel} error={problems.credential} hint={S.settings.bedrockCredentialNote}>
          <TextInput value={draft.providers.bedrock.region} onChange={(event) => setCredential(event.target.value)} />
        </Field>
      )
    }
    if (!isKeyProvider(provider)) return null
    if (view.env_keys.includes(provider)) return <p className="settings-note">{S.admin.setInEnvironment}</p>
    return (
      <Field label={S.admin.secretNameLabel} error={problems.credential}>
        <TextInput value={draft.providers[provider].key_secret} onChange={(event) => setCredential(event.target.value)} />
      </Field>
    )
  }

  const result = test.data
  return (
    <>
      <Card className="settings-card">
        <div className="settings-card-row">
          <div>
            <h2 className="settings-h2">{S.settings.enabledTitle}</h2>
            <p className="settings-sub">{S.settings.enabledNote}</p>
          </div>
          <Switch
            label={S.admin.enabled}
            checked={draft.enabled}
            onChange={(enabled) => update((current) => ({ ...current, enabled }))}
          />
        </div>
      </Card>

      <Card className="settings-card">
        <div>
          <h2 className="settings-h2">{S.settings.providerTitle}</h2>
          <p className="settings-sub">{S.settings.providerNote}</p>
        </div>
        <ChoiceCards
          label={S.admin.provider}
          value={provider}
          onChange={(next) => setProvider(next as Provider)}
          options={providers.map((id) => ({ value: id, title: PROVIDER_TITLES[id], description: S.settings.providerNotes[id] }))}
        />
        <div className="settings-grid">{credentialField()}</div>
        <div className="settings-test" data-state={test.isPending ? 'running' : result ? (result.ok ? 'ok' : 'bad') : 'idle'}>
          <Button size="sm" onClick={runTest} loading={test.isPending}>
            {S.admin.test}
          </Button>
          <div className="settings-test-text" role="status">
            {test.isPending && <span>{S.settings.testing}</span>}
            {result && (
              <>
                <strong>{result.ok ? S.admin.testOk : S.admin.testFailed}</strong>
                <span>{result.ok ? result.reply : result.error}</span>
                {result.ok && <span className="settings-sub">{S.settings.testTook(seconds)}</span>}
              </>
            )}
          </div>
        </div>
        {test.error && <Note tone="error">{errorMessage(test.error)}</Note>}
      </Card>
    </>
  )
}
