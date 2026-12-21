import { Link, useSearchParams } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import { useCan } from '../../api/hooks'
import type { Inventory } from '../../api/types'
import { useAssistant, useAssistantPage, useFeatureOn } from '../assistant/context'
import { S } from '../assistant/strings'
import { NoAccess } from '../../shell/NoAccess'
import { Button, EmptyState, ErrorState, Facts, Loading, Note, PageHeader, ProblemList, Tabs } from '../../ui'
import { AccountsTab } from './AccountsTab'
import { ServicesTab } from './ServicesTab'
import { useInventory, useSyncInventory } from './queries'
import './inventory.css'

type TabId = 'accounts' | 'services'

const tabs = [
  { id: 'accounts', label: 'Accounts' },
  { id: 'services', label: 'Services' },
]

const panelId = (tabId: string) => `inventory-panel-${tabId}`

const shortCommit = (commit: string) => commit.slice(0, 7)

function formatTime(iso: string | null): string {
  if (!iso) return 'never'
  const date = new Date(iso)
  return Number.isNaN(date.getTime()) ? iso : date.toLocaleString('en-GB', { dateStyle: 'medium', timeStyle: 'short' })
}

function Commit({ commit }: { commit: string }) {
  return (
    <span className="mono inv-commit" title={commit}>
      {shortCommit(commit)}
    </span>
  )
}

function ExplainSyncButton() {
  const assistant = useAssistant()
  const featureOn = useFeatureOn()
  if (!assistant.visible || !featureOn('explain_sync')) return null
  return (
    <Button onClick={() => assistant.open({ task: 'explain_sync', context: { page: 'inventory' } })}>
      {S.explainSync}
    </Button>
  )
}

function RejectedNote({ rejected }: { rejected: NonNullable<Inventory['rejected']> }) {
  return (
    <Note tone="warning" className="inv-note">
      <p>
        A newer commit, <Commit commit={rejected.commit} />, was rejected. What you see is the last good inventory, which stays in
        use until the problems below are fixed in git.
      </p>
      <ProblemList problems={rejected.problems} />
    </Note>
  )
}

/** The Inventory screen needs view_inventory; a person without it gets the no-access page and no request is made. */
export function InventoryPage() {
  const can = useCan()
  return can('view_inventory') ? <InventoryScreen /> : <NoAccess />
}

function InventoryScreen() {
  const can = useCan()
  useAssistantPage({ page: 'inventory' })
  const canSync = can('manage_inventory')
  const canSetSource = can('manage_connections')
  const [params, setParams] = useSearchParams()
  const inventory = useInventory()
  const sync = useSyncInventory()
  const active: TabId = params.get('tab') === 'services' ? 'services' : 'accounts'

  function selectTab(id: string) {
    const next = new URLSearchParams(params)
    next.set('tab', id)
    setParams(next)
  }

  const syncControl = canSync ? (
    <div className="inv-sync">
      {sync.isError && <span className="inv-sync-error">{errorMessage(sync.error)}</span>}
      <Button loading={sync.isPending} onClick={() => sync.mutate()}>
        Sync from git
      </Button>
    </div>
  ) : undefined

  const buildHeader = (facts?: Inventory) => (
    <PageHeader
      title="Inventory"
      lead="Defined in YAML in git, read-only here. AWS accounts, their environments and services come from the active commit."
      actions={
        facts || syncControl ? (
          <div className="inv-header-side">
            {facts && (
              <Facts
                className="inv-facts"
                items={[
                  { label: 'Active commit', value: <Commit commit={facts.commit} /> },
                  { label: 'Activated', value: formatTime(facts.activated_at) },
                  { label: 'Last checked', value: formatTime(facts.checked_at) },
                ]}
              />
            )}
            {syncControl}
          </div>
        ) : undefined
      }
    />
  )
  const header = buildHeader()

  if (inventory.isPending) {
    return (
      <>
        {header}
        <Loading />
      </>
    )
  }
  if (inventory.isError) {
    return (
      <>
        {header}
        <ErrorState error={inventory.error} onRetry={() => void inventory.refetch()} />
      </>
    )
  }

  const data = inventory.data
  const notes = (
    <>
      {data.sync_error !== '' && (
        <Note tone="warning" className="inv-note">
          The last check on {formatTime(data.sync_error_at)} failed: <span className="mono">{data.sync_error}</span>
          <ExplainSyncButton />
        </Note>
      )}
      {data.rejected && <RejectedNote rejected={data.rejected} />}
    </>
  )
  if (data.commit === '') {
    // Without an active commit there is either no source, or a source whose first sync failed or was rejected.
    const sourceProblem = data.sync_error !== '' || data.rejected !== null
    const link = canSetSource ? (
      <Link className="inv-link" to="/admin/sources">
        Set the inventory source
      </Link>
    ) : undefined
    return (
      <>
        {header}
        {notes}
        <EmptyState
          title={sourceProblem ? 'No inventory is active yet' : 'No inventory source is set'}
          action={link}
        >
          {sourceProblem
            ? 'Fix the problems above in git, then sync again.'
            : canSetSource
              ? 'Point Yumdrake at the git repository that holds the environments and services, then sync.'
              : 'Ask someone who manages connections to set the git repository the inventory is read from.'}
        </EmptyState>
      </>
    )
  }

  return (
    <>
      {buildHeader(data)}
      {notes}
      <Tabs label="Inventory sections" tabs={tabs} active={active} onChange={selectTab} panelId={panelId} />
      <div role="tabpanel" id={panelId(active)} className="inv-panel">
        {active === 'accounts' ? <AccountsTab inventory={data} /> : <ServicesTab inventory={data} />}
      </div>
    </>
  )
}
