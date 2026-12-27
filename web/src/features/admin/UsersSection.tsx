import { useEffect, useRef, useState, type FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import { useMe } from '../../auth/session'
import type { AdminUser, PasswordResetLink, UserSource } from '../../api/types'
import { Button, Card, Checkbox, ConfirmDialog, DataTable, EmptyState, ErrorState, Field, FilterBar, Loading, Note, Select, StatusPill, Tag, TextInput, useListView, type DataColumn, type ListField, type ListViewState } from '../../ui'
import { changeConflictMessage } from './messages'
import { useCreatePasswordReset, useCreateUser, useDeleteUser, useGroups, useUpdateUser, useUsers } from './usersQueries'
import './users.css'

const sourceWords: Record<UserSource, string> = {
  local: 'Local',
  saml: 'Single sign-on',
  service: 'Service',
}

const MIN_PASSWORD_LENGTH = 12

type CopyState = 'idle' | 'copied' | 'failed'

const userFields: ListField<AdminUser>[] = [
  { key: 'name', label: 'Name', sort: (user) => user.name },
  { key: 'email', label: 'Email', sort: (user) => user.email },
  { key: 'source', label: 'Sign-in', values: (user) => user.source, valueLabel: (value) => sourceWords[value as UserSource] ?? value, sort: (user) => sourceWords[user.source] },
  { key: 'group', label: 'Group', values: (user) => user.groups.map((group) => group.name), empty: 'No group', sort: (user) => user.groups.map((group) => group.name).sort().join(', ') || null },
  { key: 'signin', label: 'Last sign-in', kind: 'time', time: (user) => user.last_sign_in_at, sort: (user) => user.last_sign_in_at },
  { key: 'state', label: 'State', sort: (user) => (user.disabled ? 'Disabled' : 'Enabled') },
]
const userText = (user: AdminUser) => `${user.name} ${user.email}`

function formatLastSignIn(value: string | null) {
  if (value === null) {
    return 'Never'
  }
  return new Date(value).toLocaleString('en-GB', { dateStyle: 'medium', timeStyle: 'short' })
}

export function UsersSection() {
  const me = useMe()
  const users = useUsers()
  const [editingId, setEditingId] = useState<number | null>(null)
  // Not remembered anywhere: every visit starts with disabled users hidden.
  const [showDisabled, setShowDisabled] = useState(false)
  const list = useListView({ fields: userFields, defaultSort: { key: 'email', direction: 'asc' }, text: userText })

  if (users.isPending) {
    return <Loading />
  }
  if (users.isError) {
    return <ErrorState error={users.error} onRetry={() => void users.refetch()} />
  }
  const rows = users.data.users
  const editing = rows.find((candidate) => candidate.id === editingId)
  const visible = showDisabled ? rows : rows.filter((candidate) => !candidate.disabled)
  const shown = list.apply(visible)

  return (
    <div className="users-section">
      <Checkbox label="Show disabled users" checked={showDisabled} onChange={(event) => setShowDisabled(event.target.checked)} />
      {(visible.length > 0 || list.filtered) && <FilterBar list={list} rows={visible} shown={shown.length} noun={['user', 'users']} searchLabel="Search users" />}
      <UsersTable users={shown} list={list} canCreate={me.admin} onEditGroups={setEditingId} />
      {editing && <GroupEditor key={editing.id} user={editing} onClose={() => setEditingId(null)} />}
      {me.admin && <CreateUserForm />}
    </div>
  )
}

function UsersTable({ users, list, canCreate, onEditGroups }: { users: AdminUser[]; list: ListViewState<AdminUser>; canCreate: boolean; onEditGroups: (id: number) => void }) {
  const [confirmingId, setConfirmingId] = useState<number | null>(null)
  const me = useMe()
  const update = useUpdateUser()
  const createReset = useCreatePasswordReset()
  const remove = useDeleteUser()
  const [deleting, setDeleting] = useState<AdminUser | null>(null)
  const [failure, setFailure] = useState<{ id: number; message: string } | null>(null)
  const [sessionsLeft, setSessionsLeft] = useState<number | null>(null)
  // The link lives only here: it is shown once and is never stored or cached.
  const [resetFor, setResetFor] = useState<{ user: AdminUser; link: PasswordResetLink } | null>(null)
  const [copy, setCopy] = useState<CopyState>('idle')

  const change = (user: AdminUser, disabled: boolean) => {
    setFailure(null)
    setSessionsLeft(null)
    update.mutate(
      { id: user.id, disabled },
      {
        onSuccess: (updated) => {
          setConfirmingId(null)
          if (updated.sessions_revoked === false) {
            setSessionsLeft(user.id)
          }
        },
        onError: (error) => {
          setConfirmingId(null)
          setFailure({ id: user.id, message: changeConflictMessage(error) })
        },
      },
    )
  }

  const confirmDelete = () => {
    const target = deleting
    setDeleting(null)
    if (target === null) {
      return
    }
    setFailure(null)
    setSessionsLeft(null)
    remove.mutate(target.id, { onError: (error) => setFailure({ id: target.id, message: changeConflictMessage(error) }) })
  }

  const requestResetLink = (user: AdminUser) => {
    setFailure(null)
    setResetFor(null)
    setCopy('idle')
    createReset.mutate(user.id, {
      onSuccess: (link) => setResetFor({ user, link }),
      onError: (error) => setFailure({ id: user.id, message: errorMessage(error) }),
      onSettled: () => createReset.reset(),
    })
  }

  const copyLink = async (value: string) => {
    try {
      await navigator.clipboard.writeText(value)
      setCopy('copied')
    } catch {
      setCopy('failed')
    }
  }

  const columns: DataColumn<AdminUser>[] = [
    { key: 'name', header: 'Name', sortKey: 'name', render: (user) => <span className="users-name">{user.name}</span> },
    { key: 'email', header: 'Email', sortKey: 'email', render: (user) => <span className="mono">{user.email}</span> },
    { key: 'source', header: 'Sign-in', sortKey: 'source', render: (user) => sourceWords[user.source] },
    {
      key: 'groups',
      header: 'Groups',
      sortKey: 'group',
      render: (user) =>
        user.groups.length === 0 ? <span className="users-muted">None</span> : <span className="users-tags">{user.groups.map((group) => <Tag key={group.id}>{group.name}</Tag>)}</span>,
    },
    {
      key: 'last',
      header: 'Last sign-in',
      sortKey: 'signin',
      render: (user) => <span className="users-muted">{formatLastSignIn(user.last_sign_in_at)}</span>,
    },
    {
      key: 'state',
      header: 'State',
      sortKey: 'state',
      render: (user) =>
        user.disabled ? <StatusPill status="cancelled" label="Disabled" /> : <StatusPill status="succeeded" label="Enabled" />,
    },
    {
      key: 'actions',
      header: 'Actions',
      render: (user) => (
        <div>
          <RowActions
            user={user}
            confirming={confirmingId === user.id}
            busy={update.isPending && update.variables?.id === user.id}
            canResetLink={me.admin && user.source === 'local' && user.id !== me.id && !user.disabled}
            canEnable={me.admin}
            resetting={createReset.isPending && createReset.variables === user.id}
            onCreateResetLink={() => requestResetLink(user)}
            onEditGroups={() => onEditGroups(user.id)}
            onAskDisable={() => {
              setFailure(null)
              setConfirmingId(user.id)
            }}
            onCancel={() => setConfirmingId(null)}
            onDisable={() => change(user, true)}
            onEnable={() => change(user, false)}
            canDelete={user.id !== me.id}
            deleting={remove.isPending && remove.variables === user.id}
            onDelete={() => {
              setFailure(null)
              setDeleting(user)
            }}
          />
          {sessionsLeft === user.id && (
            <Note tone="warning">Their open sessions could not be ended. They are refused on every request anyway.</Note>
          )}
          {failure?.id === user.id && (
            <p className="users-row-error" role="alert">
              {failure.message}
            </p>
          )}
        </div>
      ),
    },
  ]

  return (
    <>
      <Card flush>
        <DataTable
          label="Users"
          columns={columns}
          rows={users}
          rowKey={(user) => user.id}
          minWidth={880}
          sorting={list.sorting}
          empty={
            list.filtered ? (
              <EmptyState title="No users match" />
            ) : (
              <EmptyState title="No users yet">
                {canCreate && 'Add the first user with the form below. '}Single sign-on users appear after their first sign-in.
              </EmptyState>
            )
          }
        />
      </Card>
      <ConfirmDialog
        open={deleting !== null}
        title={`Delete ${deleting?.name ?? ''}?`}
        body="This removes the account for good. Only users with no history can be deleted; otherwise disable them."
        confirmLabel="Delete user"
        danger
        onConfirm={confirmDelete}
        onCancel={() => setDeleting(null)}
      />
      {resetFor && (
        <Card className="users-reset">
          <p>
            Reset link for {resetFor.user.name}. This is the only time it is shown. It expires{' '}
            {new Date(resetFor.link.expires_at).toLocaleString('en-GB', { dateStyle: 'medium', timeStyle: 'short' })}.
          </p>
          <div className="users-reset-row">
            <code className="mono users-reset-value" data-testid="reset-link-value">
              {resetFor.link.link}
            </code>
            <Button onClick={() => void copyLink(resetFor.link.link)}>Copy link</Button>
          </div>
          {copy === 'copied' && <span className="users-muted">Copied</span>}
          {copy === 'failed' && <span className="users-muted">Could not copy. Select the value and copy it by hand.</span>}
        </Card>
      )}
    </>
  )
}

interface RowActionsProps {
  user: AdminUser
  confirming: boolean
  busy: boolean
  canResetLink: boolean
  canEnable: boolean
  resetting: boolean
  onCreateResetLink: () => void
  onEditGroups: () => void
  onAskDisable: () => void
  onCancel: () => void
  onDisable: () => void
  onEnable: () => void
  canDelete: boolean
  deleting: boolean
  onDelete: () => void
}

function RowActions({
  user,
  confirming,
  busy,
  canResetLink,
  canEnable,
  resetting,
  onCreateResetLink,
  onEditGroups,
  onAskDisable,
  onCancel,
  onDisable,
  onEnable,
  canDelete,
  deleting,
  onDelete,
}: RowActionsProps) {
  const container = useRef<HTMLDivElement>(null)
  const wasConfirming = useRef(false)

  // Move focus into the confirmation when it opens and back to the trigger when it closes.
  useEffect(() => {
    if (confirming) {
      container.current?.querySelector<HTMLElement>('[data-focus="confirm"]')?.focus()
    } else if (wasConfirming.current) {
      container.current?.querySelector<HTMLElement>('[data-focus="disable"]')?.focus()
    }
    wasConfirming.current = confirming
  }, [confirming])

  if (confirming) {
    return (
      <div className="users-confirm" ref={container}>
        <span>Disable {user.name}? Their sessions and tokens stop working straight away.</span>
        <Button data-focus="confirm" size="sm" variant="danger" loading={busy} aria-label={`Confirm disable of ${user.name}`} onClick={onDisable}>
          Disable user
        </Button>
        <Button size="sm" disabled={busy} onClick={onCancel}>
          Cancel
        </Button>
      </div>
    )
  }
  return (
    <div className="users-actions" ref={container}>
      <Button size="sm" aria-label={`Edit groups of ${user.name}`} onClick={onEditGroups}>
        Edit groups
      </Button>
      {canResetLink && (
        <Button size="sm" loading={resetting} aria-label={`Create reset link for ${user.name}`} onClick={onCreateResetLink}>
          Create reset link
        </Button>
      )}
      {user.disabled ? (
        // Only an administrator may bring an account back: the server refuses anyone else.
        canEnable && (
          <Button size="sm" loading={busy} aria-label={`Enable ${user.name}`} onClick={onEnable}>
            Enable
          </Button>
        )
      ) : (
        <Button data-focus="disable" size="sm" aria-label={`Disable ${user.name}`} onClick={onAskDisable}>
          Disable
        </Button>
      )}
      {canDelete && (
        <Button size="sm" variant="danger" loading={deleting} aria-label={`Delete ${user.name}`} onClick={onDelete}>
          Delete
        </Button>
      )}
    </div>
  )
}

function GroupEditor({ user, onClose }: { user: AdminUser; onClose: () => void }) {
  const groups = useGroups(true)
  const update = useUpdateUser()
  // Only manual memberships are editable; groups from single sign-on are listed read-only and never sent.
  const [chosen, setChosen] = useState<number[]>(() => user.groups.filter((group) => group.source === 'manual').map((group) => group.id))
  const fromSso = user.groups.filter((group) => group.source === 'idp')

  const toggle = (id: number, on: boolean) => setChosen((current) => (on ? [...current, id] : current.filter((value) => value !== id)))

  const save = (event: FormEvent) => {
    event.preventDefault()
    if (!groups.data) {
      return
    }
    // Send ids in the order the groups are listed, whatever order they were ticked in.
    const groupIds = groups.data.groups.filter((group) => chosen.includes(group.id)).map((group) => group.id)
    update.mutate({ id: user.id, group_ids: groupIds }, { onSuccess: onClose })
  }

  return (
    <Card>
      <form className="users-editor" onSubmit={save} aria-label={`Groups of ${user.name}`}>
        <h2>Groups of {user.name}</h2>
        {groups.isPending && <Loading />}
        {groups.isError && <ErrorState error={groups.error} onRetry={() => void groups.refetch()} />}
        {groups.data &&
          (groups.data.groups.length === 0 ? (
            <p className="users-muted">There are no groups yet. Create one under Groups and permissions.</p>
          ) : (
            <fieldset className="users-groups">
              <legend className="ui-visually-hidden">Groups</legend>
              {groups.data.groups
                .filter((group) => !fromSso.some((ref) => ref.id === group.id))
                .map((group) => (
                  <Checkbox key={group.id} label={group.name} checked={chosen.includes(group.id)} onChange={(event) => toggle(group.id, event.target.checked)} />
                ))}
            </fieldset>
          ))}
        {fromSso.length > 0 && (
          <ul className="users-sso-groups" aria-label="Groups from single sign-on">
            {fromSso.map((group) => (
              <li key={group.id}>
                <Tag>{group.name}</Tag> <span className="users-muted">From single sign-on</span>
              </li>
            ))}
          </ul>
        )}
        {update.isError && <Note tone="error">{changeConflictMessage(update.error)}</Note>}
        <div className="users-buttons">
          <Button type="submit" variant="primary" loading={update.isPending} disabled={!groups.data}>
            Save groups
          </Button>
          <Button onClick={onClose}>Cancel</Button>
        </div>
      </form>
    </Card>
  )
}

interface FormErrors {
  name?: string
  email?: string
  password?: string
  form?: string
}

function CreateUserForm() {
  const create = useCreateUser()
  const [name, setName] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [kind, setKind] = useState<'local' | 'service'>('local')
  const [errors, setErrors] = useState<FormErrors>({})

  const submit = (event: FormEvent) => {
    event.preventDefault()
    // The password is cleared at once, whatever the result.
    const secret = password
    setPassword('')

    const found: FormErrors = {}
    if (name.trim() === '') {
      found.name = 'Enter a name'
    }
    if (!email.includes('@')) {
      found.email = 'Enter a valid email address'
    }
    if (secret.length < MIN_PASSWORD_LENGTH) {
      found.password = `Password must be at least ${MIN_PASSWORD_LENGTH} characters`
    }
    setErrors(found)
    if (Object.keys(found).length > 0) {
      return
    }

    create.mutate(
      { name: name.trim(), email: email.trim(), source: kind, password: secret },
      {
        onSuccess: () => {
          setName('')
          setEmail('')
          setKind('local')
        },
        onError: (error) => {
          setErrors(error.status === 409 ? { email: error.message } : { form: errorMessage(error) })
        },
        // The error is already in local state; reset drops the variables (the password) from the mutation.
        onSettled: () => create.reset(),
      },
    )
  }

  return (
    <Card>
      <form className="users-form" onSubmit={submit} noValidate aria-label="Add a user">
        <h2>Add a user</h2>
        <div className="users-fields">
          <Field label="Name" error={errors.name}>
            <TextInput value={name} onChange={(event) => setName(event.target.value)} autoComplete="off" />
          </Field>
          <Field label="Email" error={errors.email}>
            <TextInput type="email" value={email} onChange={(event) => setEmail(event.target.value)} autoComplete="off" />
          </Field>
          <Field label="Password" hint="At least 12 characters" error={errors.password}>
            <TextInput type="password" value={password} onChange={(event) => setPassword(event.target.value)} autoComplete="new-password" />
          </Field>
          <Field label="Sign-in kind">
            <Select value={kind} onChange={(event) => setKind(event.target.value === 'service' ? 'service' : 'local')}>
              <option value="local">Local</option>
              <option value="service">Service</option>
            </Select>
          </Field>
        </div>
        {errors.form && <Note tone="error">{errors.form}</Note>}
        <div className="users-buttons">
          <Button type="submit" variant="primary" loading={create.isPending}>
            Create user
          </Button>
        </div>
      </form>
    </Card>
  )
}
