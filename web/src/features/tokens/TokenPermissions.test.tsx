import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it } from 'vitest'
import type { Grant, TokenPermissions as Permissions } from '../../api/types'
import { defaultPermissions } from './permissionChoices'
import { TokenPermissions } from './TokenPermissions'

const run: Grant = { action: 'run', label: 'dev', environment: '', folder_id: 0 }
const approve: Grant = { action: 'approve', label: '', environment: 'prod-01', folder_id: 0 }

function Harness({ initial, options, onChange }: { initial: Permissions; options: Grant[]; onChange: (value: Permissions) => void }) {
  const [value, setValue] = useState(initial)
  return (
    <TokenPermissions
      value={value}
      options={options}
      folders={[]}
      onChange={(next) => {
        setValue(next)
        onChange(next)
      }}
    />
  )
}

describe('the token permissions picker', () => {
  it('lists held grants that are not among the options, ticked', () => {
    render(<Harness initial={{ ...defaultPermissions(), grants: [approve] }} options={[run]} onChange={() => undefined} />)
    expect(screen.getByRole('checkbox', { name: 'Approve runs — Environment prod-01' })).toBeChecked()
    expect(screen.getByRole('checkbox', { name: 'Run jobs — Label dev' })).not.toBeChecked()
  })

  it('drops the grants when switching to full access', async () => {
    let latest = defaultPermissions()
    render(<Harness initial={{ ...defaultPermissions(), grants: [run] }} options={[run]} onChange={(value) => (latest = value)} />)
    await userEvent.click(screen.getByRole('radio', { name: /^Full access/ }))
    expect(latest).toEqual({ access: 'full', read_only: false, grants: [] })
  })
})
