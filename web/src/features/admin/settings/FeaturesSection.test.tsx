import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it } from 'vitest'
import type { AssistantAdminView, AssistantFeatures, AssistantSettings } from '../../../api/types'
import { storedAdminView } from '../../../test/assistantSettingsFixtures'
import { S } from '../../assistant/strings'
import { FeaturesSection } from './FeaturesSection'

const none: AssistantFeatures = { off: [], categories_off: [], tools_off: [] }

/** Holds the draft like the settings form does, and shows it so a test can read what would be saved. */
function Harness({ view, features }: { view: AssistantAdminView; features: AssistantFeatures }) {
  const [draft, setDraft] = useState<AssistantSettings>({ ...view.settings, features })
  return (
    <>
      <FeaturesSection view={view} draft={draft} problems={{}} update={(change) => setDraft(change)} usage={undefined} />
      <output data-testid="saved">{JSON.stringify(draft.features)}</output>
    </>
  )
}

const saved = () => JSON.parse(screen.getByTestId('saved').textContent ?? '') as AssistantFeatures

function renderSection(features: AssistantFeatures = none, view: AssistantAdminView = storedAdminView) {
  render(<Harness view={view} features={features} />)
  return userEvent.setup()
}

const open = (user: ReturnType<typeof userEvent.setup>, name: string) => user.click(screen.getByRole('button', { name: new RegExp(`^${name}`) }))

const rowOf = (name: string) => screen.getByRole('row', { name: new RegExp(name) })

describe('FeaturesSection', () => {
  it('warns that the switches apply to everyone', () => {
    renderSection()
    expect(screen.getByText(S.settings.features.warning)).toBeInTheDocument()
  })

  it('draws a row per feature of the catalogue, with its slot and needed tools', () => {
    renderSection()
    const row = rowOf('Explain failure')
    expect(within(row).getByText('get_run, get_run_log')).toBeInTheDocument()
    expect(within(row).getByText('Deep')).toBeInTheDocument()
    expect(within(row).getByText(S.settings.features.pillOn)).toBeInTheDocument()
  })

  it('switching a feature off lists it in off and shows "Off for everyone"', async () => {
    const user = renderSection()
    await user.click(screen.getByRole('switch', { name: S.settings.features.switchFor('Plan summary') }))
    expect(saved().off).toEqual(['plan_summary'])
    expect(within(rowOf('Plan summary')).getByText(S.settings.features.pillOff)).toBeInTheDocument()
  })

  it('shows "Stopped: tool get_plan is off" when only that tool\'s own switch is off', async () => {
    const user = renderSection()
    await open(user, 'Runs')
    await user.click(screen.getByRole('switch', { name: S.settings.features.toolSwitch('get_plan') }))
    expect(within(rowOf('Plan summary')).getByText('Stopped: tool get_plan is off')).toBeInTheDocument()
    expect(within(rowOf('Explain failure')).getByText(S.settings.features.pillOn)).toBeInTheDocument()
  })

  it('names the category, not its tools, when a category the feature needs is off', async () => {
    const user = renderSection()
    await user.click(screen.getByRole('switch', { name: S.settings.features.categorySwitch('Runs') }))
    expect(within(rowOf('Plan summary')).getByText('Stopped: Runs is off')).toBeInTheDocument()
    expect(within(rowOf('Explain failure')).getByText('Stopped: Runs is off')).toBeInTheDocument()
    expect(within(rowOf('^Ask')).getByText(S.settings.features.pillOn)).toBeInTheDocument()
  })

  it('a category switch keeps the per-tool choices', async () => {
    const user = renderSection({ ...none, tools_off: ['get_plan'] })
    await open(user, 'Runs')
    const category = screen.getByRole('switch', { name: S.settings.features.categorySwitch('Runs') })
    await user.click(category)
    expect(saved()).toEqual({ off: [], categories_off: ['runs'], tools_off: ['get_plan'] })
    expect(screen.getByRole('switch', { name: S.settings.features.toolSwitch('get_plan') })).not.toBeChecked()
    await user.click(category)
    expect(saved()).toEqual({ off: [], categories_off: [], tools_off: ['get_plan'] })
  })

  it('shows whoami as on and locked', () => {
    renderSection()
    const lock = screen.getByRole('switch', { name: S.settings.features.toolSwitch('whoami') })
    expect(lock).toBeChecked()
    expect(lock).toBeDisabled()
  })

  it('draws an id the page does not know by its id', () => {
    const view = { ...storedAdminView, catalogue: { features: [{ id: 'check_deploy_unknown', needs: ['list_runs'] }], categories: [{ id: 'future_category', tools: ['get_logs'] }] } }
    renderSection(none, view)
    expect(screen.getByRole('switch', { name: S.settings.features.switchFor('check_deploy_unknown') })).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: S.settings.features.categorySwitch('future_category') })).toBeInTheDocument()
  })
})
