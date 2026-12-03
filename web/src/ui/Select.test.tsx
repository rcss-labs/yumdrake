import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { Field } from './Field'
import { Select } from './Select'
import { chooseOption } from '../test/select'

function Versions({ onChange = () => {}, initial = '1.0.0' }: { onChange?: (value: string) => void; initial?: string }) {
  const [value, setValue] = useState(initial)
  return (
    <Field label="Version">
      <Select
        value={value}
        onChange={(event) => {
          setValue(event.target.value)
          onChange(event.target.value)
        }}
      >
        <option value="1.0.0">1.0.0</option>
        <option value="1.1.0">1.1.0</option>
        <option value="1.1.1" disabled>
          1.1.1 (broken)
        </option>
        <option value="2.0.0">2.0.0</option>
      </Select>
    </Field>
  )
}

const combobox = () => screen.getByRole('combobox', { name: 'Version' })

describe('Select', () => {
  it('is named by its Field label and shows the chosen option while closed', () => {
    render(<Versions initial="1.1.0" />)
    expect(combobox()).toHaveTextContent('1.1.0')
    expect(combobox()).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  })

  it('opens on click with a focused search box, and closes with Escape returning focus', async () => {
    const user = userEvent.setup()
    render(<Versions />)
    await user.click(combobox())
    expect(combobox()).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByPlaceholderText('Search…')).toHaveFocus()
    expect(within(screen.getByRole('listbox')).getAllByRole('option')).toHaveLength(4)
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
    expect(combobox()).toHaveFocus()
  })

  it('opens from the keyboard: Enter, Space, Alt+Down, and a typed character that seeds the search', async () => {
    const user = userEvent.setup()
    render(<Versions />)
    combobox().focus()
    await user.keyboard('{Enter}')
    expect(screen.getByRole('listbox')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await user.keyboard(' ')
    expect(screen.getByRole('listbox')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await user.keyboard('{Alt>}{ArrowDown}{/Alt}')
    expect(screen.getByRole('listbox')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await user.keyboard('2')
    expect(screen.getByPlaceholderText('Search…')).toHaveValue('2')
    expect(within(screen.getByRole('listbox')).getAllByRole('option')).toHaveLength(1)
  })

  it('filters by case-insensitive substring and says when nothing matches', async () => {
    const user = userEvent.setup()
    render(
      <Select aria-label="Env" defaultValue="Prod">
        <option value="Prod">Prod</option>
        <option value="preprod">preprod</option>
        <option value="dev">dev</option>
      </Select>,
    )
    await user.click(screen.getByRole('combobox', { name: 'Env' }))
    await user.type(screen.getByPlaceholderText('Search…'), 'PROD')
    expect(within(screen.getByRole('listbox')).getAllByRole('option').map((option) => option.textContent)).toEqual([
      'Prod',
      'preprod',
    ])
    await user.clear(screen.getByPlaceholderText('Search…'))
    await user.type(screen.getByPlaceholderText('Search…'), 'zzz')
    expect(screen.queryAllByRole('option')).toHaveLength(0)
    expect(screen.getByText('No matches')).toBeInTheDocument()
  })

  it('moves the active option with the arrows, skipping disabled ones, and selects with Enter', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<Versions onChange={onChange} />)
    await user.click(combobox())
    const search = screen.getByPlaceholderText('Search…')
    const active = () => search.getAttribute('aria-activedescendant')
    const optionNamed = (name: string) => screen.getByRole('option', { name })
    expect(active()).toBe(optionNamed('1.0.0').id)
    await user.keyboard('{ArrowDown}')
    expect(active()).toBe(optionNamed('1.1.0').id)
    await user.keyboard('{ArrowDown}')
    expect(active()).toBe(optionNamed('2.0.0').id)
    await user.keyboard('{Home}')
    expect(active()).toBe(optionNamed('1.0.0').id)
    await user.keyboard('{End}')
    expect(active()).toBe(optionNamed('2.0.0').id)
    await user.keyboard('{Enter}')
    expect(onChange).toHaveBeenCalledWith('2.0.0')
    expect(combobox()).toHaveTextContent('2.0.0')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
    expect(combobox()).toHaveFocus()
  })

  it('renders disabled options that cannot be chosen', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<Versions onChange={onChange} />)
    await user.click(combobox())
    const broken = screen.getByRole('option', { name: '1.1.1 (broken)' })
    expect(broken).toHaveAttribute('aria-disabled', 'true')
    await user.click(broken)
    expect(onChange).not.toHaveBeenCalled()
    expect(screen.getByRole('listbox')).toBeInTheDocument()
  })

  it('selects with the mouse and calls onChange with target.value and name like a native select', async () => {
    const user = userEvent.setup()
    const seen: Array<[string, string, string]> = []
    render(
      <Select
        aria-label="Kind"
        name="kind"
        onChange={(event) => seen.push([event.target.value, event.currentTarget.value, event.target.name])}
      >
        <option value="a">Alpha</option>
        <option value="b">Beta</option>
      </Select>,
    )
    await chooseOption(user, screen.getByRole('combobox', { name: 'Kind' }), 'Beta')
    expect(seen).toEqual([['b', 'b', 'kind']])
    expect(screen.getByRole('combobox', { name: 'Kind' })).toHaveTextContent('Beta')
  })

  it('keeps showing the controlled value when the parent does not change it', async () => {
    const user = userEvent.setup()
    render(
      <Select aria-label="Fixed" value="a" onChange={() => {}}>
        <option value="a">Alpha</option>
        <option value="b">Beta</option>
      </Select>,
    )
    await chooseOption(user, screen.getByRole('combobox', { name: 'Fixed' }), 'b')
    expect(screen.getByRole('combobox', { name: 'Fixed' })).toHaveTextContent('Alpha')
  })

  it('marks the selected option and groups options under their optgroup label', async () => {
    const user = userEvent.setup()
    render(
      <Select aria-label="Env" value="dev-1" onChange={() => {}}>
        <option value="">Choose</option>
        <optgroup label="Account 111">
          <option value="dev-1">dev-1</option>
        </optgroup>
      </Select>,
    )
    await user.click(screen.getByRole('combobox', { name: 'Env' }))
    expect(screen.getByRole('option', { name: 'dev-1' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByRole('group', { name: 'Account 111' })).toBeInTheDocument()
  })

  it('closes on an outside click', async () => {
    const user = userEvent.setup()
    render(
      <>
        <Versions />
        <button type="button">Elsewhere</button>
      </>,
    )
    await user.click(combobox())
    await user.click(screen.getByRole('button', { name: 'Elsewhere' }))
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  })

  it('does not open when disabled', async () => {
    const user = userEvent.setup()
    render(
      <Select aria-label="Locked" disabled defaultValue="b">
        <option value="a">Alpha</option>
        <option value="b">Beta</option>
      </Select>,
    )
    await user.click(screen.getByRole('combobox', { name: 'Locked' }))
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: 'Locked' })).toBeDisabled()
  })

  it('works uncontrolled and submits the chosen value through a hidden input', async () => {
    const user = userEvent.setup()
    const { container } = render(
      <form>
        <Select aria-label="Pick" name="pick" defaultValue="b">
          <option value="a">Alpha</option>
          <option value="b">Beta</option>
        </Select>
      </form>,
    )
    const formData = () => new FormData(container.querySelector('form')!)
    expect(formData().get('pick')).toBe('b')
    await chooseOption(user, screen.getByRole('combobox', { name: 'Pick' }), 'Alpha')
    expect(formData().get('pick')).toBe('a')
  })
})
