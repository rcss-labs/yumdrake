import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { connectionsManagerMe, failNext, mockState, requests } from '../../test/server'

async function openSection() {
  const rendered = renderApp(<App />, { route: '/admin/helm', me: connectionsManagerMe })
  await screen.findByLabelText('Image')
  await screen.findByRole('button', { name: 'Add repository' })
  return rendered
}

const puts = () => requests.filter((request) => request.method === 'PUT' && request.path === '/api/v1/settings/helm')
const repositoryRequests = (method: string) =>
  requests.filter((request) => request.method === method && request.path.startsWith('/api/v1/admin/helm-repositories'))

const digest = `registry.example/helm@sha256:${'a'.repeat(64)}`

describe('the Helm section: settings', () => {
  it('shows the stored settings, with timeouts in minutes and the clusters of each run location', async () => {
    mockState().helm = {
      image: digest,
      helm_version: '3.16.2',
      diff_version: '3.9.11',
      kubectl_version: '1.31.2',
      clusters: [{ run_location: 'prod-eu', cluster: 'prod-cluster' }],
      diff_timeout_seconds: 900,
      approval_timeout_seconds: 86400,
      helm_timeout_seconds: 600,
      updated_at: '2026-12-01T10:00:00Z',
      updated_by: 'Dana Levi',
    }
    await openSection()
    await waitFor(() => expect(screen.getByLabelText('Diff timeout')).toHaveValue(15))
    expect(screen.getByLabelText('Image')).toHaveValue(digest)
    expect(screen.getByLabelText('Helm version')).toHaveValue('3.16.2')
    expect(screen.getByLabelText('helm-diff version')).toHaveValue('3.9.11')
    expect(screen.getByLabelText('kubectl version')).toHaveValue('1.31.2')
    expect(screen.getByLabelText('Approval timeout')).toHaveValue(1440)
    expect(screen.getByLabelText('Helm timeout')).toHaveValue(10)
    expect(screen.getByLabelText('Run location')).toHaveValue('prod-eu')
    expect(screen.getByLabelText('Cluster')).toHaveValue('prod-cluster')
    expect(screen.getByText(/Last changed by Dana Levi/)).toBeInTheDocument()
    expect(screen.queryByText('Helm steps fail their plan until an image is set.')).not.toBeInTheDocument()
  })

  it('says the range of each timeout in minutes, and the inputs carry the same limits', async () => {
    await openSection()
    expect(screen.getByLabelText('Diff timeout')).toHaveAccessibleDescription('Minutes, 1 to 360')
    expect(screen.getByLabelText('Diff timeout')).toHaveAttribute('min', '1')
    expect(screen.getByLabelText('Diff timeout')).toHaveAttribute('max', '360')
    expect(screen.getByLabelText('Approval timeout')).toHaveAccessibleDescription('Minutes, 5 to 10080')
    expect(screen.getByLabelText('Approval timeout')).toHaveAttribute('min', '5')
    expect(screen.getByLabelText('Approval timeout')).toHaveAttribute('max', '10080')
    expect(screen.getByLabelText('Helm timeout')).toHaveAccessibleDescription('Minutes, 1 to 360')
  })

  it('says that Helm steps fail their plan until an image is set', async () => {
    await openSection()
    expect(screen.getByText('Helm steps fail their plan until an image is set.')).toBeInTheDocument()
    await userEvent.type(screen.getByLabelText('Image'), digest)
    expect(screen.queryByText('Helm steps fail their plan until an image is set.')).not.toBeInTheDocument()
  })

  it('saves the settings with the timeouts converted to seconds and the clusters as entered', async () => {
    await openSection()
    await userEvent.type(screen.getByLabelText('Image'), digest)
    await userEvent.type(screen.getByLabelText('Helm version'), '3.16.2')
    await userEvent.type(screen.getByLabelText('helm-diff version'), '3.9.11')
    await userEvent.type(screen.getByLabelText('kubectl version'), '1.31.2')
    await userEvent.clear(screen.getByLabelText('Diff timeout'))
    await userEvent.type(screen.getByLabelText('Diff timeout'), '20')
    await userEvent.clear(screen.getByLabelText('Approval timeout'))
    await userEvent.type(screen.getByLabelText('Approval timeout'), '60')
    await userEvent.clear(screen.getByLabelText('Helm timeout'))
    await userEvent.type(screen.getByLabelText('Helm timeout'), '5')
    await userEvent.click(screen.getByRole('button', { name: 'Add cluster' }))
    await userEvent.type(screen.getAllByLabelText('Run location').at(-1)!, 'dev-us')
    await userEvent.type(screen.getAllByLabelText('Cluster').at(-1)!, 'dev-cluster')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Settings saved')).toBeInTheDocument()
    expect(puts()[0]!.body).toEqual({
      image: digest,
      helm_version: '3.16.2',
      diff_version: '3.9.11',
      kubectl_version: '1.31.2',
      clusters: [{ run_location: 'dev-us', cluster: 'dev-cluster' }],
      diff_timeout_seconds: 1200,
      approval_timeout_seconds: 3600,
      helm_timeout_seconds: 300,
    })
  })

  it('says the k8s-* steps use the same image and clusters and need the kubectl version', async () => {
    await openSection()
    expect(screen.getByLabelText('kubectl version')).toHaveAccessibleDescription(/k8s-\* steps/)
    expect(screen.getByLabelText('kubectl version')).toHaveAccessibleDescription(/same image and clusters/)
  })

  it('saves an empty kubectl version, which leaves the k8s-* steps unconfigured', async () => {
    await openSection()
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Settings saved')).toBeInTheDocument()
    expect(puts()[0]!.body).toMatchObject({ kubectl_version: '' })
  })

  it.each(['1.31', 'v1.31.2', '1.31.2-eks', '1.31.x'])('refuses the kubectl version %s before sending anything', async (version) => {
    await openSection()
    await userEvent.type(screen.getByLabelText('kubectl version'), version)
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('The kubectl version must be exact, for example 1.31.2.')).toBeInTheDocument()
    expect(puts()).toHaveLength(0)
    expect(screen.queryByText('Settings saved')).not.toBeInTheDocument()
  })

  it('mentions the k8s-* steps in what the section is for', async () => {
    await openSection()
    expect(screen.getByText(/k8s-\* steps/, { selector: '.conn-intro p' })).toBeInTheDocument()
  })

  it('removes a cluster row the administrator takes out', async () => {
    mockState().helm = {
      image: digest,
      helm_version: '3.16.2',
      diff_version: '3.9.11',
      kubectl_version: '1.31.2',
      clusters: [
        { run_location: 'prod-eu', cluster: 'prod-cluster' },
        { run_location: 'dev-us', cluster: 'dev-cluster' },
      ],
      diff_timeout_seconds: 900,
      approval_timeout_seconds: 86400,
      helm_timeout_seconds: 600,
    }
    await openSection()
    await userEvent.click(await screen.findByRole('button', { name: 'Remove cluster prod-cluster' }))
    expect(screen.queryByDisplayValue('prod-cluster')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Settings saved')).toBeInTheDocument()
    expect(puts()[0]!.body).toMatchObject({ clusters: [{ run_location: 'dev-us', cluster: 'dev-cluster' }] })
  })

  it('shows the server reason when it refuses the settings', async () => {
    await openSection()
    failNext('PUT', '/api/v1/settings/helm', 400, 'invalid', 'helm_version is required')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('helm_version is required')).toBeInTheDocument()
    expect(screen.queryByText('Settings saved')).not.toBeInTheDocument()
  })
})

describe('the Helm section: private repositories', () => {
  const stored = {
    id: 1,
    name: 'charts-internal',
    url: 'https://charts.example.com',
    username: 'ci',
    password_hint: 'k3Xq',
    version: 1,
    created_at: '2026-11-20T10:00:00Z',
    updated_at: '2026-11-20T10:00:00Z',
  }

  it('filters repositories by type and sorts them by a column header', async () => {
    mockState().helmRepositories = [
      { ...stored, id: 1, name: 'charts-internal' },
      { ...stored, id: 2, name: 'registry', url: 'oci://registry.example.com/helm' },
    ]
    const user = userEvent.setup()
    await openSection()
    await screen.findByRole('table', { name: 'Helm repositories' })
    const repoNames = () => within(screen.getByRole('table', { name: 'Helm repositories' })).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    expect(repoNames()).toEqual(['charts-internal', 'registry'])
    await user.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Type' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Type' })).getByRole('checkbox', { name: /^OCI registry/ }))
    expect(repoNames()).toEqual(['registry'])
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: 'Reset' }))
    await user.click(screen.getByRole('button', { name: 'Name' }))
    expect(repoNames()).toEqual(['registry', 'charts-internal'])
  })

  it('lists each repository with its masked password, never the password itself', async () => {
    mockState().helmRepositories = [stored]
    await openSection()
    const row = within(screen.getByRole('table', { name: 'Helm repositories' })).getByRole('row', { name: /charts-internal/ })
    expect(within(row).getByText('https://charts.example.com')).toBeInTheDocument()
    expect(within(row).getByText('ci')).toBeInTheDocument()
    expect(within(row).getByText('••••k3Xq')).toBeInTheDocument()
  })

  it('adds a repository, sends its password once, and shows only the masked hint afterwards', async () => {
    await openSection()
    await userEvent.click(screen.getByRole('button', { name: 'Add repository' }))
    await userEvent.type(screen.getByLabelText('Name'), 'oci-mirror')
    await userEvent.type(screen.getByLabelText('URL'), 'oci://registry.example.com/charts')
    await userEvent.type(screen.getByLabelText('Username'), 'robot')
    await userEvent.type(screen.getByLabelText('Password'), 'sekret-value-9Zq8')
    await userEvent.click(screen.getByRole('button', { name: 'Save repository' }))
    const row = await screen.findByRole('row', { name: /oci-mirror/ })
    expect(repositoryRequests('POST')[0]!.body).toEqual({
      name: 'oci-mirror',
      url: 'oci://registry.example.com/charts',
      username: 'robot',
      password: 'sekret-value-9Zq8',
    })
    expect(within(row).getByText('••••9Zq8')).toBeInTheDocument()
    expect(screen.queryByText(/sekret-value/)).not.toBeInTheDocument()
  })

  it('keeps the stored password when an edit leaves the password empty', async () => {
    mockState().helmRepositories = [stored]
    await openSection()
    await userEvent.click(await screen.findByRole('button', { name: 'Edit charts-internal' }))
    await userEvent.clear(screen.getByLabelText('Username'))
    await userEvent.type(screen.getByLabelText('Username'), 'ci-2')
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(repositoryRequests('PUT')).toHaveLength(1))
    const body = repositoryRequests('PUT')[0]!.body as Record<string, unknown>
    expect(body).toMatchObject({ url: 'https://charts.example.com', username: 'ci-2', version: 1 })
    expect(body).not.toHaveProperty('password')
  })

  it('shows the server reason when a changed URL is saved without the password', async () => {
    mockState().helmRepositories = [stored]
    await openSection()
    await userEvent.click(await screen.findByRole('button', { name: 'Edit charts-internal' }))
    await userEvent.clear(screen.getByLabelText('URL'))
    await userEvent.type(screen.getByLabelText('URL'), 'https://charts2.example.com')
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    expect(await screen.findByText('a new url needs the password sent again')).toBeInTheDocument()
  })

  it('empties the password field after a failed save, so the password does not stay in the form', async () => {
    mockState().helmRepositories = [stored]
    await openSection()
    await userEvent.click(await screen.findByRole('button', { name: 'Edit charts-internal' }))
    await userEvent.type(screen.getByLabelText('Password'), 'new-secret-7Lm2')
    failNext('PUT', '/api/v1/admin/helm-repositories/1', 409, 'conflict', 'the repository changed; reload it')
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    expect(await screen.findByText('the repository changed; reload it')).toBeInTheDocument()
    expect(screen.getByLabelText('Password')).toHaveValue('')
  })

  it('shows Set, and no masked characters, for a stored password shorter than 8 characters', async () => {
    mockState().helmRepositories = [{ ...stored, password_hint: '' }]
    await openSection()
    const row = within(screen.getByRole('table', { name: 'Helm repositories' })).getByRole('row', { name: /charts-internal/ })
    expect(within(row).getByText('Set')).toBeInTheDocument()
    expect(within(row).queryByText(/••••/)).not.toBeInTheDocument()
    await userEvent.click(within(row).getByRole('button', { name: 'Edit charts-internal' }))
    expect(screen.getByText('Stored encrypted.')).toBeInTheDocument()
  })

  it('says what deleting a repository does to the steps that pull from it', async () => {
    mockState().helmRepositories = [stored]
    await openSection()
    await userEvent.click(await screen.findByRole('button', { name: 'Delete charts-internal' }))
    expect(
      screen.getByText(
        'The stored password is deleted for good. Steps whose chart is in this repository will pull it without a login, which fails for a private repository.',
      ),
    ).toBeInTheDocument()
  })

  it('names an empty cluster row, so its remove button has a clear name', async () => {
    await openSection()
    await userEvent.click(screen.getByRole('button', { name: 'Add cluster' }))
    expect(screen.getByRole('button', { name: 'Remove this cluster row' })).toBeInTheDocument()
  })

  it('deletes a repository once the administrator confirms it', async () => {
    mockState().helmRepositories = [stored]
    await openSection()
    await userEvent.click(await screen.findByRole('button', { name: 'Delete charts-internal' }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete repository' }))
    await waitFor(() => expect(screen.queryByRole('row', { name: /charts-internal/ })).not.toBeInTheDocument())
    expect(repositoryRequests('DELETE')).toHaveLength(1)
  })
})
