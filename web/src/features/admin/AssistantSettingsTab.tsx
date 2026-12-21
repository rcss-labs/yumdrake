import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { AssistantAdminView, AssistantSettings, AssistantUsageView } from '../../api/types'
import { Button, Card, ErrorState, Loading, Note } from '../../ui'
import { useAssistantAdmin, useSaveAssistantSettings } from '../assistant/queries'
import { S } from '../assistant/strings'
import { formProblems } from './assistantForm'
import { useAssistantUsage } from './assistantUsageQueries'
import { AccessSection } from './settings/AccessSection'
import { FeaturesSection } from './settings/FeaturesSection'
import { countOn } from './settings/featureState'
import { LimitsSection } from './settings/LimitsSection'
import { ModelsSection } from './settings/ModelsSection'
import { PolicySection } from './settings/PolicySection'
import { providerTitle, ProviderSection } from './settings/ProviderSection'
import { SECTIONS, type SectionId } from './settings/sections'
import { SettingsAside } from './settings/SettingsAside'
import type { SectionProps } from './settings/types'
import { usd } from './settings/format'
import './settings/settings.css'

const BODIES: Record<SectionId, (props: SectionProps) => React.JSX.Element> = {
  provider: ProviderSection,
  models: ModelsSection,
  access: AccessSection,
  features: FeaturesSection,
  policy: PolicySection,
  limits: LimitsSection,
}

function sectionHint(id: SectionId, draft: AssistantSettings, view: AssistantAdminView | undefined): string {
  switch (id) {
    case 'provider':
      return providerTitle(draft.provider)
    case 'models':
      return S.settings.modelsHint
    case 'access':
      return S.settings.ceilings[draft.level].title
    case 'features': {
      if (!view) return ''
      const n = countOn(view.catalogue, draft.features)
      return S.settings.featuresHint(n.features, n.featuresTotal, n.tools, n.toolsTotal)
    }
    case 'policy':
      return S.settings.labelCount(Object.keys(draft.policy.labels).length + 1)
    case 'limits':
      return draft.budget.monthly_usd > 0 ? S.settings.capPerMonth(usd(draft.budget.monthly_usd)) : S.settings.noCap
  }
}

interface NavProps {
  section: SectionId
  onSection: (id: SectionId) => void
  draft?: AssistantSettings
  view?: AssistantAdminView
}

function SectionNav({ section, onSection, draft, view }: NavProps) {
  return (
    <nav aria-label={S.settings.sectionsLabel} className="settings-nav">
      {SECTIONS.map((id) => (
        <button key={id} type="button" aria-current={id === section ? 'true' : undefined} onClick={() => onSection(id)}>
          <span>{S.settings.sections[id]}</span>
          {draft && <span className="settings-nav-hint">{sectionHint(id, draft, view)}</span>}
        </button>
      ))}
    </nav>
  )
}

interface FormProps extends NavProps {
  view: AssistantAdminView
  usage: AssistantUsageView | undefined
}

function AssistantForm({ view, usage, section, onSection }: FormProps) {
  const [draft, setDraft] = useState<AssistantSettings>(view.settings)
  const save = useSaveAssistantSettings()
  const problems = formProblems(draft, view)
  const blocked = Object.keys(problems).length > 0
  const dirty = JSON.stringify(draft) !== JSON.stringify(view.settings)

  const update: SectionProps['update'] = (change) => {
    save.reset()
    setDraft(change)
  }

  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (blocked) return
    save.reset()
    save.mutate(draft)
  }

  const Body = BODIES[section]
  const note = dirty ? S.settings.unsaved : save.isSuccess ? S.admin.saved : S.settings.saveNote

  return (
    <div className="settings">
      <SectionNav section={section} onSection={onSection} draft={draft} view={view} />
      <form className="settings-main" onSubmit={submit} noValidate>
        <Body view={view} draft={draft} problems={problems} update={update} usage={usage} />
        {save.error && <Note tone="error">{errorMessage(save.error)}</Note>}
        <div className="settings-savebar">
          <span className="settings-sub" role="status">
            {note}
          </span>
          <div className="settings-savebar-actions">
            <Button disabled={!dirty} onClick={() => setDraft(view.settings)}>
              {S.settings.discard}
            </Button>
            <Button type="submit" variant="primary" disabled={blocked} loading={save.isPending}>
              {S.admin.save}
            </Button>
          </div>
        </div>
      </form>
      <SettingsAside />
    </div>
  )
}

/** Cards of the right size with a placeholder in each, so nothing jumps when the settings arrive. */
function SettingsLoading({ section, onSection }: NavProps) {
  return (
    <div className="settings">
      <SectionNav section={section} onSection={onSection} />
      <div className="settings-main">
        <Card className="settings-card settings-skeleton">
          <Loading />
        </Card>
        <Card className="settings-card settings-skeleton">
          <Loading />
        </Card>
      </div>
      <aside className="settings-aside">
        <Card className="settings-card settings-skeleton">
          <Loading />
        </Card>
      </aside>
    </div>
  )
}

export interface AssistantSettingsTabProps {
  section: SectionId
  onSection: (id: SectionId) => void
}

export function AssistantSettingsTab({ section, onSection }: AssistantSettingsTabProps) {
  const view = useAssistantAdmin()
  // The month's use only fills in the hints, so the form shows without it.
  const usage = useAssistantUsage('this_month')
  if (view.error) return <ErrorState error={view.error} onRetry={() => void view.refetch()} />
  if (!view.data) return <SettingsLoading section={section} onSection={onSection} />
  return <AssistantForm view={view.data} usage={usage.data} section={section} onSection={onSection} />
}
