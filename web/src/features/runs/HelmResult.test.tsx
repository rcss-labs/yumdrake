import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { HelmView } from '../../api/types'
import { HelmResult } from './HelmResult'

const summary = {
  add: 2,
  change: 1,
  remove: 1,
  resources: [
    { change: 'add', kind: 'Deployment', namespace: 'shop', name: 'web' },
    { change: 'change', kind: 'ConfigMap', namespace: 'shop', name: 'web-config' },
    { change: 'remove', api: 'batch/v1', kind: 'Job', namespace: 'shop', name: 'migrate' },
    { change: 'add', kind: 'ClusterRole', name: 'web-reader' },
  ],
}

const view: HelmView = {
  phase: 'awaiting_approval',
  summary,
  cluster: 'prod-cluster',
  namespace: 'shop',
  release: 'web',
  chart: 'oci://registry.example.com/charts/web',
  version: '1.4.2',
  commit: '0123456789abcdef0123',
  from_revision: 7,
}

describe('HelmResult', () => {
  it.each([
    ['inspecting', 'Inspecting'],
    ['diffed', 'Diffed'],
    ['no_changes', 'No changes'],
    ['not_installed', 'Not installed'],
    ['awaiting_approval', 'Waiting for approval'],
    ['rejected', 'Rejected'],
    ['expired', 'The approval expired'],
    ['changing', 'Changing the release'],
    ['done', 'Done'],
    ['failed', 'Failed'],
    ['cancelled', 'Cancelled'],
  ])('words the %s phase', (phase, words) => {
    render(<HelmResult view={{ phase, cluster: 'c', namespace: 'n', release: 'r' }} />)
    expect(screen.getByText(words)).toBeInTheDocument()
  })

  it('names the release, its namespace and the cluster', () => {
    render(<HelmResult view={view} />)
    expect(screen.getByText('Release web in namespace shop on cluster prod-cluster')).toBeInTheDocument()
  })

  it('names the chart with its version, and the commit cut to twelve characters', () => {
    render(<HelmResult view={view} />)
    expect(screen.getByText('Chart oci://registry.example.com/charts/web, version 1.4.2')).toBeInTheDocument()
    expect(screen.getByText('Commit 0123456789ab')).toBeInTheDocument()
    expect(screen.queryByText(/0123456789abcdef/)).not.toBeInTheDocument()
  })

  it('shows the chart without a version for a local chart', () => {
    render(<HelmResult view={{ ...view, chart: 'chart', version: undefined }} />)
    expect(screen.getByText('Chart chart')).toBeInTheDocument()
  })

  it('shows the counts of the change and a row per resource with its kind, namespace, name and change', () => {
    render(<HelmResult view={view} />)
    expect(screen.getByText('2 to add, 1 to change, 1 to remove')).toBeInTheDocument()
    const table = screen.getByRole('table', { name: 'Resources' })
    expect(within(table).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell').map((cell) => cell.textContent))).toEqual([
      ['add', 'Deployment', 'shop', 'web'],
      ['change', 'ConfigMap', 'shop', 'web-config'],
      ['remove', 'Job', 'shop', 'migrate'],
      ['add', 'ClusterRole', '', 'web-reader'],
    ])
  })

  it('says when the resources were cut, and that the counts are exact', () => {
    render(<HelmResult view={{ ...view, summary: { ...summary, truncated: true } }} />)
    expect(screen.getByText('and more, not listed (the counts above are exact)')).toBeInTheDocument()
  })

  it('names the approvers, and the revisions before and after the change', () => {
    render(<HelmResult view={{ ...view, phase: 'done', approved_by: ['ana', 'ben'], revision: 8 }} />)
    expect(screen.getByText('Approved by ana, ben')).toBeInTheDocument()
    expect(screen.getByText('Was at revision 7')).toBeInTheDocument()
    expect(screen.getByText('Now at revision 8')).toBeInTheDocument()
  })

  it('says values and manifests are never shown', () => {
    render(<HelmResult view={view} />)
    expect(screen.getByText('Values and rendered manifests are never shown.')).toBeInTheDocument()
  })
})
