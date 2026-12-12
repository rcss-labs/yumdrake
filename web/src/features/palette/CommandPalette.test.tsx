import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { AssistantContext, type AssistantApi, type AssistantOpenRequest } from '../assistant/context'
import { renderApp } from '../../test/render'
import { adminMe } from '../../test/fixtures'
import { CommandPalette } from './CommandPalette'
import { runItem } from './items'
import { MAX_RECENT, P, type PaletteItem } from './types'

const items: PaletteItem[] = [
  { id: 'page:/jobs', kind: 'page', title: 'Jobs', subtitle: 'All jobs', target: { kind: 'navigate', to: '/jobs' } },
  { id: 'job:deploy-api', kind: 'job', title: 'Deploy API', subtitle: 'Backend', target: { kind: 'navigate', to: '/jobs/deploy-api' } },
  { id: 'service:billing', kind: 'service', title: 'Billing', target: { kind: 'navigate', to: '/services/billing' } },
  { id: 'action:ask', kind: 'action', title: P.askTitle, target: { kind: 'ask' } },
]

// Stand-ins for the modules other tasks implement: the same contract, simple behaviour.
const store = vi.hoisted(() => ({ recent: [] as string[] }))

vi.mock('./usePaletteItems', () => ({ usePaletteItems: () => items }))
vi.mock('./recent', () => ({
  loadRecent: () => [...store.recent],
  rememberRecent: (_userId: number, id: string) => {
    store.recent = [id, ...store.recent.filter((entry) => entry !== id)].slice(0, MAX_RECENT)
    return store.recent
  },
}))
vi.mock('./search', () => {
  const runNumberFrom = (query: string): number | null => {
    const match = /^#?\s*(\d{1,9})$/.exec(query.trim())
    return match && Number(match[1]) > 0 ? Number(match[1]) : null
  }
  return {
    runNumberFrom,
    searchItems: (all: PaletteItem[], query: string, recentIds: string[]) => {
      const needle = query.trim().toLowerCase()
      const run = runNumberFrom(query)
      const hits = all.filter((item) => item.title.toLowerCase().includes(needle))
      const ordered = [...hits.filter((item) => recentIds.includes(item.id)), ...hits.filter((item) => !recentIds.includes(item.id))]
      return run === null ? ordered : [runItem(run), ...ordered]
    },
  }
})

function assistantApi(): AssistantApi {
  return { status: undefined, visible: true, open: vi.fn<(request: AssistantOpenRequest) => void>(), setPage: vi.fn(), focus: null, setFocus: vi.fn() }
}

function Harness({ api }: { api: AssistantApi }) {
  const [open, setOpen] = useState(false)
  return (
    <AssistantContext.Provider value={api}>
      <button type="button" onClick={() => setOpen(true)}>
        opener
      </button>
      <CommandPalette open={open} onClose={() => setOpen(false)} />
    </AssistantContext.Provider>
  )
}

async function openPalette(api: AssistantApi = assistantApi()) {
  const view = renderApp(<Harness api={api} />, { me: adminMe })
  const opener = await screen.findByRole('button', { name: 'opener' })
  opener.focus()
  await userEvent.click(opener)
  const input = await screen.findByRole('combobox', { name: P.inputLabel })
  return { ...view, api, opener, input }
}

beforeEach(() => {
  store.recent = []
})

describe('the command palette', () => {
  it('opens with the input focused and lists results in a listbox', async () => {
    const { input } = await openPalette()
    expect(screen.getByRole('dialog', { name: P.dialogLabel })).toBeInTheDocument()
    expect(input).toHaveFocus()
    const list = screen.getByRole('listbox', { name: P.listLabel })
    expect(input).toHaveAttribute('aria-controls', list.id)
    const options = within(list).getAllByRole('option')
    expect(options).toHaveLength(items.length)
    expect(options[0]).toHaveAccessibleName(/^Jobs/)
    expect(within(options[0] as HTMLElement).getByText(P.kindTag.page)).toBeInTheDocument()
    expect(input).toHaveAttribute('aria-activedescendant', options[0]?.id)
    expect(options[0]).toHaveAttribute('aria-selected', 'true')
  })

  it('typing filters the options', async () => {
    const { input } = await openPalette()
    await userEvent.type(input, 'deploy')
    const options = screen.getAllByRole('option')
    expect(options).toHaveLength(1)
    expect(options[0]).toHaveAccessibleName(/^Deploy API/)
  })

  it('arrow keys move aria-activedescendant and wrap', async () => {
    const { input } = await openPalette()
    const options = screen.getAllByRole('option')
    const lastId = options[options.length - 1]?.id
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    expect(input).toHaveAttribute('aria-activedescendant', options[1]?.id)
    fireEvent.keyDown(input, { key: 'ArrowUp' })
    fireEvent.keyDown(input, { key: 'ArrowUp' })
    expect(input).toHaveAttribute('aria-activedescendant', lastId)
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    expect(input).toHaveAttribute('aria-activedescendant', options[0]?.id)
    fireEvent.keyDown(input, { key: 'End' })
    expect(input).toHaveAttribute('aria-activedescendant', lastId)
    fireEvent.keyDown(input, { key: 'Home' })
    expect(input).toHaveAttribute('aria-activedescendant', options[0]?.id)
  })

  it('Enter opens the active entry and closes', async () => {
    const { input, location } = await openPalette()
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(location().pathname).toBe('/jobs/deploy-api')
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('clicking an entry opens it', async () => {
    const { location } = await openPalette()
    await userEvent.click(screen.getByRole('option', { name: /^Billing/ }))
    expect(location().pathname).toBe('/services/billing')
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('Escape closes and gives focus back to the opener', async () => {
    const { input, opener } = await openPalette()
    fireEvent.keyDown(input, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(opener).toHaveFocus()
  })

  it('the native cancel event closes it too', async () => {
    const { opener } = await openPalette()
    screen.getByRole('dialog').dispatchEvent(new Event('cancel', { cancelable: true }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(opener).toHaveFocus()
  })

  it('a click on the backdrop closes it', async () => {
    await openPalette()
    fireEvent.click(screen.getByRole('dialog'), { clientX: -5, clientY: -5 })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('a chosen entry is listed first, tagged Recent, next time', async () => {
    const first = await openPalette()
    await userEvent.click(screen.getByRole('option', { name: /^Billing/ }))
    first.unmount()
    await openPalette()
    const options = screen.getAllByRole('option')
    expect(options[0]).toHaveAccessibleName(/^Billing/)
    expect(within(options[0] as HTMLElement).getByText(P.recentTag)).toBeInTheDocument()
  })

  it('typing a number offers that run', async () => {
    const { input, location } = await openPalette()
    await userEvent.type(input, '42')
    const option = screen.getByRole('option', { name: /^Run #42/ })
    expect(option).toBeInTheDocument()
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(location().pathname).toBe('/runs/42')
  })

  it('the Ask entry opens the assistant', async () => {
    const { api } = await openPalette()
    await userEvent.click(screen.getByRole('option', { name: new RegExp(`^${P.askTitle}`) }))
    expect(api.open).toHaveBeenCalledWith({ task: 'ask', context: { page: 'other' } })
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('shows a status when nothing matches', async () => {
    const { input } = await openPalette()
    await userEvent.type(input, 'zzz')
    expect(screen.getByRole('status')).toHaveTextContent(P.noMatches('zzz'))
    expect(screen.queryByRole('option')).toBeNull()
    expect(input).not.toHaveAttribute('aria-activedescendant')
  })

  it('aria-expanded is false when nothing matches', async () => {
    const { input } = await openPalette()
    expect(input).toHaveAttribute('aria-expanded', 'true')
    await userEvent.type(input, 'zzz')
    expect(input).toHaveAttribute('aria-expanded', 'false')
  })

  it('the status region stays mounted and is empty while results show', async () => {
    await openPalette()
    expect(screen.getByRole('status').textContent).toBe('')
  })
})
