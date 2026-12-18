import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { connectionsManagerMe, failNext, mockState, requests } from '../../test/server'

async function openSection() {
  const rendered = renderApp(<App />, { route: '/admin/terragrunt', me: connectionsManagerMe })
  await screen.findByLabelText('Image')
  return rendered
}

const puts = () => requests.filter((request) => request.method === 'PUT' && request.path === '/api/v1/settings/terragrunt')

const digest = `registry.example/terragrunt@sha256:${'a'.repeat(64)}`

describe('the Terragrunt section', () => {
  it('shows the stored settings, with timeouts in minutes', async () => {
    mockState().terragrunt = {
      image: digest,
      other_images: ['registry.example/tofu@sha256:' + 'b'.repeat(64)],
      run_locations: ['prod-eu', 'dev-us'],
      plan_timeout_seconds: 900,
      approval_timeout_seconds: 172800,
      apply_timeout_seconds: 5400,
      max_parallelism: 8,
      plan_retention: 'leg',
      updated_at: '2026-11-20T10:00:00Z',
      updated_by: 'Dana Levi',
    }
    await openSection()
    await waitFor(() => expect(screen.getByLabelText('Plan timeout')).toHaveValue(15))
    expect(screen.getByLabelText('Image')).toHaveValue(digest)
    expect(screen.getByLabelText('Other allowed images')).toHaveValue(`registry.example/tofu@sha256:${'b'.repeat(64)}`)
    expect(screen.getByLabelText('Allowed run locations')).toHaveValue('prod-eu\ndev-us')
    expect(screen.getByLabelText('Approval timeout')).toHaveValue(2880)
    expect(screen.getByLabelText('Apply timeout')).toHaveValue(90)
    expect(screen.getByLabelText('Max parallelism')).toHaveValue(8)
    expect(screen.getByRole('button', { name: 'Delete at the end of the step' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByText(/Last changed by Dana Levi/)).toBeInTheDocument()
    expect(screen.queryByText('Terragrunt steps fail their plan until an image is set.')).not.toBeInTheDocument()
  })

  it('says the range of each timeout in minutes, and the inputs carry the same limits', async () => {
    await openSection()
    expect(screen.getByLabelText('Plan timeout')).toHaveAccessibleDescription('Minutes, 1 to 360')
    expect(screen.getByLabelText('Plan timeout')).toHaveAttribute('min', '1')
    expect(screen.getByLabelText('Plan timeout')).toHaveAttribute('max', '360')
    expect(screen.getByLabelText('Approval timeout')).toHaveAccessibleDescription('Minutes, 5 to 10080')
    expect(screen.getByLabelText('Approval timeout')).toHaveAttribute('min', '5')
    expect(screen.getByLabelText('Approval timeout')).toHaveAttribute('max', '10080')
    expect(screen.getByLabelText('Apply timeout')).toHaveAccessibleDescription('Minutes, 1 to 360')
    expect(screen.getByLabelText('Apply timeout')).toHaveAttribute('min', '1')
    expect(screen.getByLabelText('Apply timeout')).toHaveAttribute('max', '360')
  })

  it('saves the timeouts converted to seconds', async () => {
    await openSection()
    await userEvent.type(screen.getByLabelText('Image'), ` ${digest}`)
    await userEvent.clear(screen.getByLabelText('Plan timeout'))
    await userEvent.type(screen.getByLabelText('Plan timeout'), '20')
    await userEvent.clear(screen.getByLabelText('Approval timeout'))
    await userEvent.type(screen.getByLabelText('Approval timeout'), '60')
    await userEvent.clear(screen.getByLabelText('Apply timeout'))
    await userEvent.type(screen.getByLabelText('Apply timeout'), '45')
    await userEvent.clear(screen.getByLabelText('Max parallelism'))
    await userEvent.type(screen.getByLabelText('Max parallelism'), '2')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Settings saved')).toBeInTheDocument()
    expect(puts()[0]!.body).toEqual({
      image: digest,
      other_images: [],
      run_locations: [],
      plan_timeout_seconds: 1200,
      approval_timeout_seconds: 3600,
      apply_timeout_seconds: 2700,
      max_parallelism: 2,
      plan_retention: 'run',
    })
    expect(mockState().terragrunt).toMatchObject({ image: digest, plan_timeout_seconds: 1200, apply_timeout_seconds: 2700 })
  })

  it('drops blank lines from the image and run location lists', async () => {
    await openSection()
    await userEvent.type(screen.getByLabelText('Other allowed images'), '  registry.example/tofu@sha256:cc  {enter}   {enter}')
    await userEvent.type(screen.getByLabelText('Allowed run locations'), 'prod-eu{enter}{enter}   {enter}dev-us ')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Settings saved')).toBeInTheDocument()
    expect(puts()[0]!.body).toMatchObject({
      other_images: ['registry.example/tofu@sha256:cc'],
      run_locations: ['prod-eu', 'dev-us'],
    })
  })

  it('saves the plan file retention the administrator picks', async () => {
    await openSection()
    await userEvent.click(screen.getByRole('button', { name: 'Delete at the end of the step' }))
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Settings saved')).toBeInTheDocument()
    expect(puts()[0]!.body).toMatchObject({ plan_retention: 'leg' })
  })

  it('shows the server\'s reason when it refuses the settings', async () => {
    await openSection()
    failNext('PUT', '/api/v1/settings/terragrunt', 400, 'invalid', 'max_parallelism must be between 1 and 64')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('max_parallelism must be between 1 and 64')).toBeInTheDocument()
    expect(screen.queryByText('Settings saved')).not.toBeInTheDocument()
  })

  it('says that Terragrunt steps fail their plan until an image is set', async () => {
    await openSection()
    expect(screen.getByText('Terragrunt steps fail their plan until an image is set.')).toBeInTheDocument()
    await userEvent.type(screen.getByLabelText('Image'), digest)
    expect(screen.queryByText('Terragrunt steps fail their plan until an image is set.')).not.toBeInTheDocument()
  })
})
