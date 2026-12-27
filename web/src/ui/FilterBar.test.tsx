import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { DataTable } from './DataTable'
import { FilterBar } from './FilterBar'
import { applyListView, sectionView, type ListField, type ListView, type SectionChoice } from './listView'
import { SectionControls } from './SectionControls'
import { useListView } from './useListView'

interface Row {
  name: string
  env: string
}
const rows: Row[] = [
  { name: 'web', env: 'staging' },
  { name: 'api', env: 'prod-us' },
  { name: 'billing', env: 'prod-us' },
]
const fields: ListField<Row>[] = [
  { key: 'name', label: 'Name', sort: (row) => row.name },
  { key: 'env', label: 'Environment', values: (row) => row.env, sort: (row) => row.env },
]
const defaultSort = { key: 'name', direction: 'asc' } as const

function Address() {
  return <p data-testid="address">{useLocation().search}</p>
}

function List() {
  const list = useListView({ fields, defaultSort, text: (row: Row) => row.name })
  const shown = list.apply(rows)
  return (
    <>
      <FilterBar list={list} rows={rows} shown={shown.length} searchLabel="Search services" noun={['service', 'services']} />
      <DataTable
        label="Services"
        columns={[
          { key: 'name', header: 'Name', render: (row) => row.name, sortKey: 'name' },
          { key: 'env', header: 'Environment', render: (row) => row.env, sortKey: 'env' },
          { key: 'note', header: 'Note', render: () => '' },
        ]}
        sorting={list.sorting}
        rows={shown}
        rowKey={(row) => row.name}
        empty={<p>No match</p>}
      />
      <Address />
    </>
  )
}
const open = (address = '/') =>
  render(
    <MemoryRouter initialEntries={[address]}>
      <List />
    </MemoryRouter>,
  )
const names = () => screen.queryAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
const bar = () => within(screen.getByRole('group', { name: 'Filter and sort' }))
const address = () => screen.getByTestId('address').textContent

describe('FilterBar', () => {
  it('filters by a chosen value, counts, keeps it in the address, and resets', async () => {
    const user = userEvent.setup()
    open()
    expect(screen.getByRole('status')).toHaveTextContent('3 services')
    await user.click(bar().getByRole('button', { name: 'Environment' }))
    const menu = screen.getByRole('dialog', { name: 'Environment' })
    await user.click(within(menu).getByRole('checkbox', { name: 'prod-us 2' }))
    expect(names()).toEqual(['api', 'billing'])
    expect(screen.getByRole('status')).toHaveTextContent('2 of 3 services')
    expect(address()).toBe('?env=prod-us')
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Environment prod-us' })).toHaveFocus()
    await user.click(screen.getByRole('button', { name: 'Reset' }))
    expect(names()).toEqual(['api', 'billing', 'web'])
    expect(address()).toBe('')
  })

  it('removes one filter with its cross and leaves the search', async () => {
    const user = userEvent.setup()
    open('/?env=staging&q=api')
    expect(screen.getByText('No match')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Remove the filter Environment' }))
    expect(names()).toEqual(['api'])
    expect(address()).toBe('?q=api')
  })

  it('sorts from the menu and from a column header, and tells which column is sorted', async () => {
    const user = userEvent.setup()
    open()
    await user.click(screen.getByRole('button', { name: 'Sort: Name, A to Z' }))
    await user.click(screen.getByRole('button', { name: 'Z to A' }))
    expect(names()).toEqual(['web', 'billing', 'api'])
    await user.click(screen.getByRole('radio', { name: 'Environment' }))
    await user.keyboard('{Escape}')
    expect(screen.getByRole('columnheader', { name: 'Environment' })).toHaveAttribute('aria-sort', 'ascending')
    await user.click(screen.getByRole('button', { name: 'Name' }))
    expect(names()).toEqual(['api', 'billing', 'web'])
    expect(within(screen.getByRole('columnheader', { name: 'Note' })).queryByRole('button')).not.toBeInTheDocument()
  })
})

it('gives a section its own filter and sort, and lets it go back to the main sort', async () => {
  const main: ListView = { q: '', filters: {}, sort: defaultSort }
  function Section() {
    const [choice, setChoice] = useState<SectionChoice>()
    const shown = applyListView(rows, fields, sectionView(choice, main))
    return (
      <>
        <SectionControls name="Backend" fields={fields} rows={rows} main={main} choice={choice} onChange={setChoice} />
        <p>{shown.map((row) => row.name).join(' ')}</p>
      </>
    )
  }
  const user = userEvent.setup()
  render(<Section />)
  await user.click(screen.getByRole('button', { name: 'Sort Backend: same as main' }))
  await user.click(screen.getByRole('button', { name: 'Z to A' }))
  expect(screen.getByText('web billing api')).toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'Use the main sort' }))
  expect(screen.getByText('api billing web')).toBeInTheDocument()
  await user.keyboard('{Escape}')
  await user.click(screen.getByRole('button', { name: 'Filter Backend' }))
  await user.click(within(screen.getByRole('group', { name: 'Environment' })).getByRole('checkbox', { name: 'staging 1' }))
  expect(screen.getByText('web')).toBeInTheDocument()
  await user.keyboard('{Escape}')
  await user.click(screen.getByRole('button', { name: 'Clear the filter of Backend' }))
  expect(screen.getByText('api billing web')).toBeInTheDocument()
})

it('names the sort itself when a list has no main bar to follow', async () => {
  const user = userEvent.setup()
  render(<SectionControls name="guides" fields={fields} rows={rows} choice={{ filters: {}, sort: { key: 'name', direction: 'desc' } }} onChange={() => {}} />)
  await user.click(screen.getByRole('button', { name: 'Sort guides: Name, Z to A' }))
  expect(screen.queryByRole('button', { name: 'Use the main sort' })).not.toBeInTheDocument()
})
