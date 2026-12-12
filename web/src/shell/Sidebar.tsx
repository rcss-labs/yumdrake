import { useState } from 'react'
import { Link, NavLink } from 'react-router-dom'
import { errorMessage } from '../api/client'
import type { Action, Me } from '../api/types'
import { canSomewhere } from '../auth/permissions'
import { useMe, useSignOut } from '../auth/session'
import { AskButton } from '../features/assistant/AskButton'
import { useApprovals } from '../features/runs/queries'
import { Icon, type IconName } from '../ui'
import { Logo } from '../ui/Logo'

interface NavItem {
  to: string
  label: string
  icon: IconName
  /** Shown only to a person who holds this action (an administrator holds all). */
  action?: Action
}

// Groups are separated by a gap, as in the mockup.
const navGroups: NavItem[][] = [
  [
    { to: '/', label: 'Overview', icon: 'overview' },
    { to: '/step-health', label: 'Step health', icon: 'runs' },
    { to: '/jobs', label: 'Jobs', icon: 'jobs' },
    { to: '/runs', label: 'Runs', icon: 'runs' },
    { to: '/queue', label: 'Queue', icon: 'queue' },
    { to: '/approvals', label: 'Approvals', icon: 'approvals' },
    { to: '/schedules', label: 'Schedules', icon: 'schedule' },
    { to: '/freezes', label: 'Freezes', icon: 'freeze' },
  ],
  [
    { to: '/inventory', label: 'Inventory', icon: 'inventory', action: 'view_inventory' },
    { to: '/secrets', label: 'Secrets', icon: 'secrets', action: 'view_secrets' },
  ],
  [
    { to: '/cli', label: 'CLI', icon: 'cli' },
    { to: '/how-to', label: 'How-to', icon: 'howto' },
    { to: '/reference', label: 'Steps and blocks', icon: 'reference' },
  ],
]

const adminItem: NavItem = { to: '/admin', label: 'Admin', icon: 'admin' }

function seesAdmin(me: Me): boolean {
  return (
    me.admin ||
    canSomewhere(me, 'manage_connections') ||
    canSomewhere(me, 'manage_access') ||
    canSomewhere(me, 'view_audit')
  )
}

const approvalsRefreshMs = 30_000

/** How many waiting runs this person may approve; 0 while loading or when the request fails. */
function useApprovalCount(): number {
  const approvals = useApprovals({ refetchInterval: approvalsRefreshMs })
  return approvals.data?.approvals.filter((item) => item.can_approve).length ?? 0
}

function SidebarLink({ item, count = 0 }: { item: NavItem; count?: number }) {
  return (
    <NavLink
      to={item.to}
      end={item.to === '/'}
      className="shell-nav"
      aria-label={count > 0 ? `${item.label}, ${count} waiting` : undefined}
    >
      <Icon name={item.icon} />
      <span>{item.label}</span>
      {count > 0 && (
        <span className="shell-count" aria-hidden="true">
          {count}
        </span>
      )}
    </NavLink>
  )
}

export function Sidebar() {
  const me = useMe()
  const signOut = useSignOut()
  const approvalCount = useApprovalCount()
  const [signingOut, setSigningOut] = useState(false)
  const [signOutError, setSignOutError] = useState('')

  async function onSignOut() {
    setSigningOut(true)
    setSignOutError('')
    try {
      await signOut()
    } catch (error) {
      setSignOutError(`We could not sign you out. ${errorMessage(error)}`)
      setSigningOut(false)
    }
  }

  const groups = navGroups.map((group) => group.filter((item) => item.action === undefined || canSomewhere(me, item.action)))
    .filter((group) => group.length > 0)
  if (seesAdmin(me)) {
    groups[groups.length - 1]?.push(adminItem)
  }

  return (
    <div className="shell-side">
      <div className="shell-brand">
        <Logo />
        Yumdrake
      </div>
      <AskButton />
      <nav aria-label="Main" className="shell-navlist">
        {groups.map((group) => (
          <div key={group[0]?.to} className="shell-navgroup">
            {group.map((item) => (
              <SidebarLink key={item.to} item={item} count={item.to === '/approvals' ? approvalCount : 0} />
            ))}
          </div>
        ))}
      </nav>
      <div className="shell-me">
        <Link to="/profile" aria-label="Your profile" className="shell-me-link">
          <div>
            <div className="shell-me-name">{me.name}</div>
            <div className="shell-me-email">{me.email}</div>
          </div>
        </Link>
        <button type="button" className="shell-signout" disabled={signingOut} onClick={() => void onSignOut()}>
          Sign out
        </button>
        {signOutError && (
          <p className="shell-signout-error" role="alert">
            {signOutError}
          </p>
        )}
      </div>
    </div>
  )
}
