import { useRef, useState, type FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import { ApiError } from '../../api/error'
import type { Action, AdminGrant, AdminGroup, CreateGrantRequest, Folder, IdpMapping } from '../../api/types'
import { folderText } from '../jobs/folderPaths'
import { Button, Card, Checkbox, DataTable, EmptyState, ErrorState, Field, FilterBar, Loading, Note, Select, TextInput, applyListView, toggleSort, useListView, type ListField, type ListSort } from '../../ui'
import {
  useAddGrants,
  useEditGrants,
  useCreateGroup,
  useFolderChoices,
  useGrants,
  useGroups,
  useInventoryChoices,
  useMappings,
  usePutMapping,
  useRemoveGrant,
  type GrantFailure,
  useRemoveMapping,
  useSetGroupAdmin,
} from './groupsQueries'
import { ACTION_WORDS, FOLDERLESS_ACTIONS, GRANTABLE_ACTIONS, isGlobal } from './grantWords'
import { labelError } from './labels'
import { changeConflictMessage } from './messages'
import './groups.css'

const hasFolderScope = (action: Action) => !isGlobal(action) && !FOLDERLESS_ACTIONS.includes(action)

function describeError(error: unknown): string {
  if (error instanceof ApiError && error.status === 403) {
    return `${error.message || 'You do not have permission to do this.'}`
  }
  return errorMessage(error)
}

interface GrantItem {
  id: number
  kind: 'label' | 'environment' | 'other'
  value: string
}

/** One table row: the grants of one action and folder that are limited by a single label or environment. */
interface GrantRow {
  key: string
  action: Action
  folderId: number
  items: GrantItem[]
}

/**
 * Grants of the same action and folder that each carry one label or one environment share a row, so a person
 * who ticked several values sees one line. Grants with no scope (or, from older data, both) keep their own row.
 */
function groupGrants(grants: AdminGrant[]): GrantRow[] {
  const rows: GrantRow[] = []
  const byKey = new Map<string, GrantRow>()
  for (const grant of grants) {
    const single = !isGlobal(grant.action) && (grant.label !== '') !== (grant.environment !== '')
    const item: GrantItem = single
      ? grant.label
        ? { id: grant.id, kind: 'label', value: grant.label }
        : { id: grant.id, kind: 'environment', value: grant.environment }
      : { id: grant.id, kind: 'other', value: '' }
    const key = single ? `${grant.action}|${grant.folder_id}` : `grant-${grant.id}`
    const existing = byKey.get(key)
    if (existing) {
      existing.items.push(item)
      continue
    }
    const row: GrantRow = { key, action: grant.action, folderId: grant.folder_id, items: [item] }
    byKey.set(key, row)
    rows.push(row)
  }
  return rows
}

function scopeText(row: GrantRow, grants: Map<number, AdminGrant>): string {
  if (isGlobal(row.action)) return 'Not scoped'
  const values = (kind: GrantItem['kind']) => row.items.filter((item) => item.kind === kind).map((item) => item.value)
  const labels = values('label')
  const environments = values('environment')
  if (labels.length === 0 && environments.length === 0) {
    const grant = grants.get(row.items[0]?.id ?? 0)
    const parts = [grant?.label ? `Label ${grant.label}` : '', grant?.environment ? `Environment ${grant.environment}` : ''].filter(Boolean)
    return parts.length > 0 ? parts.join(', ') : 'Any environment'
  }
  return [
    labels.length > 0 ? `${labels.length > 1 ? 'Labels' : 'Label'} ${labels.join(', ')}` : '',
    environments.length > 0 ? `${environments.length > 1 ? 'Environments' : 'Environment'} ${environments.join(', ')}` : '',
  ]
    .filter(Boolean)
    .join('; ')
}

/** Older data may hold a grant with both a label and an environment; the form cannot express it, so editing would widen it. */
function hasBothScopes(row: GrantRow, grants: Map<number, AdminGrant>): boolean {
  return row.items.some((item) => {
    const grant = grants.get(item.id)
    return item.kind === 'other' && !!grant && grant.label !== '' && grant.environment !== ''
  })
}

/** A group with the actions its grants give, for the filters above the cards. */
interface GroupRow extends AdminGroup {
  actions: Action[]
}

const groupFields: ListField<GroupRow>[] = [
  { key: 'name', label: 'Name', sort: (group) => group.name },
  { key: 'members', label: 'Members', kind: 'number', sort: (group) => group.member_count },
  {
    key: 'type',
    label: 'Type',
    values: (group) => (group.admin ? 'admin' : 'regular'),
    valueLabel: (value) => (value === 'admin' ? 'Administrator group' : 'Regular group'),
    sort: (group) => (group.admin ? 'Administrator group' : 'Regular group'),
  },
  { key: 'permission', label: 'Permission', values: (group) => group.actions, valueLabel: (value) => ACTION_WORDS[value as Action] ?? value, empty: 'No grants', always: (group) => group.admin },
]

const folderScopeText = (row: GrantRow, folders: Folder[]) => {
  if (!hasFolderScope(row.action)) return 'Not scoped'
  if (!row.folderId) return 'Any folder'
  const folder = folders.find((candidate) => candidate.id === row.folderId)
  return folder ? folderText(folder) : `Folder ${row.folderId}`
}

/** The columns of a group's grants table that sort. The table keeps its order until a header is clicked. */
const grantFields = (grants: Map<number, AdminGrant>, folders: Folder[]): ListField<GrantRow>[] => [
  { key: 'action', label: 'Action', sort: (row) => ACTION_WORDS[row.action] },
  { key: 'where', label: 'Label or environment', sort: (row) => scopeText(row, grants) },
  { key: 'folder', label: 'Folder', sort: (row) => folderScopeText(row, folders) },
]

function memberCount(count: number): string {
  return `${count} ${count === 1 ? 'member' : 'members'}`
}

export function GroupsSection() {
  const groups = useGroups()
  const grants = useGrants()
  const mappings = useMappings()
  const folders = useFolderChoices()
  const inventory = useInventoryChoices()
  // One row is edited at a time, across all groups.
  const [editing, setEditing] = useState<{ groupId: number; key: string } | null>(null)
  const list = useListView({ fields: groupFields, defaultSort: { key: 'name', direction: 'asc' }, text: (group: GroupRow) => group.name })

  if (groups.isPending || grants.isPending || mappings.isPending) {
    return <Loading />
  }
  const failed = groups.error ?? grants.error ?? mappings.error
  if (failed || !groups.data || !grants.data || !mappings.data) {
    return (
      <ErrorState
        error={failed ?? new Error('The groups could not be loaded.')}
        onRetry={() => {
          void groups.refetch()
          void grants.refetch()
          void mappings.refetch()
        }}
      />
    )
  }

  const folderList = folders.data?.folders ?? []
  const environments = inventory.data?.environments ?? []
  const labels = [...new Set(environments.map((environment) => environment.label))].sort()
  const groupRows: GroupRow[] = groups.data.groups.map((group) => ({
    ...group,
    actions: [...new Set(grants.data.grants.filter((grant) => grant.group_id === group.id).map((grant) => grant.action))],
  }))
  const shownGroups = list.apply(groupRows)

  return (
    <div className="groups-stack">
      <CreateGroupForm />
      {groups.data.groups.length === 0 && (
        <Card>
          <EmptyState title="No groups yet">Create a group above, then add grants to it.</EmptyState>
        </Card>
      )}
      {(groupRows.length > 0 || list.filtered) && <FilterBar list={list} rows={groupRows} shown={shownGroups.length} noun={['group', 'groups']} searchLabel="Search groups" />}
      {groupRows.length > 0 && shownGroups.length === 0 && (
        <Card>
          <EmptyState title="No groups match" />
        </Card>
      )}
      {shownGroups.map((group) => (
        <GroupCard
          key={group.id}
          group={group}
          grants={grants.data.grants.filter((grant) => grant.group_id === group.id)}
          folders={folderList}
          environmentNames={environments.map((environment) => environment.name)}
          labels={labels}
          editingKey={editing?.groupId === group.id ? editing.key : null}
          onEdit={(key) => setEditing(key === null ? null : { groupId: group.id, key })}
        />
      ))}
      <MappingsCard mappings={mappings.data.mappings} groups={groups.data.groups} />
    </div>
  )
}

function CreateGroupForm() {
  const create = useCreateGroup()
  const [name, setName] = useState('')

  const submit = (event: FormEvent) => {
    event.preventDefault()
    create.mutate({ name: name.trim() }, { onSuccess: () => setName('') })
  }

  return (
    <Card>
      <form className="groups-inline-form" onSubmit={submit} aria-label="Create group">
        <Field label="Group name" error={create.error ? describeError(create.error) : undefined}>
          <TextInput value={name} onChange={(event) => setName(event.target.value)} />
        </Field>
        <Button type="submit" variant="primary" loading={create.isPending} disabled={name.trim() === ''}>
          Create group
        </Button>
      </form>
    </Card>
  )
}

interface GroupCardProps {
  group: AdminGroup
  grants: AdminGrant[]
  folders: Folder[]
  environmentNames: string[]
  labels: string[]
  editingKey: string | null
  onEdit: (key: string | null) => void
}

function GroupCard({ group, grants, folders, environmentNames, labels, editingKey, onEdit }: GroupCardProps) {
  const setAdmin = useSetGroupAdmin()
  const removeGrant = useRemoveGrant()
  const [confirming, setConfirming] = useState<number | null>(null)
  // Today's order until a header is clicked; kept here, not in the address, because every group has its own table.
  const [grantSort, setGrantSort] = useState<ListSort>({ key: '', direction: 'asc' })
  const headingId = `group-${group.id}-name`
  const allRows = groupGrants(grants)
  const grantsById = new Map(grants.map((grant) => [grant.id, grant]))
  const rows = applyListView(allRows, grantFields(grantsById, folders), { q: '', filters: {}, sort: grantSort })
  const sortGrants = (key: string) => setGrantSort(toggleSort(grantFields(grantsById, folders), grantSort, key))
  const editingRow = editingKey === null ? undefined : allRows.find((row) => row.key === editingKey)

  const adminError = setAdmin.error
    ? setAdmin.error.status === 409
      ? changeConflictMessage(setAdmin.error)
      : describeError(setAdmin.error)
    : undefined

  const folderName = (id: number) => {
    const folder = folders.find((candidate) => candidate.id === id)
    return folder ? folderText(folder) : `Folder ${id}`
  }

  return (
    <section className="ui-card groups-card" aria-labelledby={headingId}>
      <header className="groups-card-head">
        <h2 id={headingId}>{group.name}</h2>
        <span className="groups-meta">{memberCount(group.member_count)}</span>
        <label className="groups-switch">
          <input
            type="checkbox"
            role="switch"
            aria-label={`Administrator group: ${group.name}`}
            checked={group.admin}
            disabled={setAdmin.isPending}
            onChange={(event) => setAdmin.mutate({ id: group.id, admin: event.target.checked })}
          />
          <span>Administrator group</span>
        </label>
      </header>
      {adminError && <Note tone="error">{adminError}</Note>}

      <DataTable
        label={`Grants of ${group.name}`}
        rows={rows}
        rowKey={(row) => row.key}
        minWidth={520}
        sorting={{ sort: grantSort, onSort: sortGrants }}
        empty={
          group.admin ? (
            <EmptyState title="Nothing to grant">
              Administrators can do everything. Grants are not needed for this group.
            </EmptyState>
          ) : (
            <EmptyState title="No grants yet">Add one below. A group with no grants can only view.</EmptyState>
          )
        }
        columns={[
          {
            key: 'action',
            header: 'Action',
            sortKey: 'action',
            render: (row) => ACTION_WORDS[row.action],
          },
          {
            key: 'where',
            header: 'Label or environment',
            sortKey: 'where',
            render: (row) => scopeText(row, grantsById),
          },
          {
            key: 'folder',
            header: 'Folder',
            sortKey: 'folder',
            render: (row) =>
              !hasFolderScope(row.action)
                ? 'Not scoped'
                : row.folderId
                  ? folderName(row.folderId)
                  : 'Any folder',
          },
          {
            key: 'remove',
            header: <span className="ui-visually-hidden">Actions</span>,
            className: 'groups-actions',
            render: (row) => (
              <span className="groups-remove-list">
                {!hasBothScopes(row, grantsById) && (
                  <Button size="sm" aria-label={`Edit grant ${ACTION_WORDS[row.action]}, ${scopeText(row, grantsById)}`} onClick={() => onEdit(row.key)}>
                    Edit
                  </Button>
                )}
                {row.items.map((item) =>
                  confirming === item.id ? (
                    <span className="groups-confirm" key={item.id}>
                      <Button
                        size="sm"
                        variant="danger"
                        loading={removeGrant.isPending}
                        onClick={() =>
                          removeGrant.mutate(item.id, {
                            onSettled: () => setConfirming(null),
                          })
                        }
                      >
                        Confirm remove
                      </Button>
                      <Button size="sm" onClick={() => setConfirming(null)}>
                        Keep grant
                      </Button>
                    </span>
                  ) : (
                    <Button size="sm" key={item.id} onClick={() => setConfirming(item.id)}>
                      {row.items.length > 1 ? `Remove ${item.kind} ${item.value}` : 'Remove grant'}
                    </Button>
                  ),
                )}
              </span>
            ),
          },
        ]}
      />
      {removeGrant.error && <Note tone="error">{describeError(removeGrant.error)}</Note>}

      {editingRow ? (
        <GrantForm
          key={editingRow.key}
          group={group}
          folders={folders}
          environmentNames={environmentNames}
          labels={labels}
          editing={editingRow}
          onClose={() => onEdit(null)}
        />
      ) : (
        <GrantForm group={group} folders={folders} environmentNames={environmentNames} labels={labels} />
      )}
    </section>
  )
}

interface GrantFormProps {
  group: AdminGroup
  folders: Folder[]
  environmentNames: string[]
  labels: string[]
  /** The row being edited; without it the form adds grants. */
  editing?: GrantRow
  onClose?: () => void
}

type ScopeKind = 'any' | 'labels' | 'environments'

function describeFailures(failures: GrantFailure[]): string {
  return failures.map(({ value, error }) => `${value || 'Grant'}: ${describeError(error)}`).join(' ')
}

const itemKey = (kind: string, value: string) => `${kind}:${value}`

function rowScope(row: GrantRow): ScopeKind {
  if (row.items.every((item) => item.kind === 'label')) return 'labels'
  if (row.items.every((item) => item.kind === 'environment')) return 'environments'
  return 'any'
}

const rowValues = (row: GrantRow | undefined, kind: GrantItem['kind']) =>
  row ? row.items.filter((item) => item.kind === kind).map((item) => item.value) : []

function GrantForm({ group, folders, environmentNames, labels: knownLabels, editing, onClose }: GrantFormProps) {
  const add = useAddGrants()
  const edit = useEditGrants()
  const [action, setAction] = useState<Action>(editing?.action ?? 'run')
  const [scope, setScope] = useState<ScopeKind>(editing ? rowScope(editing) : 'any')
  const [pickedLabels, setPickedLabels] = useState<string[]>(rowValues(editing, 'label'))
  const [otherLabel, setOtherLabel] = useState('')
  const [pickedEnvironments, setPickedEnvironments] = useState<string[]>(rowValues(editing, 'environment'))
  const [folderId, setFolderId] = useState(editing?.folderId ? String(editing.folderId) : '')
  const [failures, setFailures] = useState<GrantFailure[]>([])
  const [leftovers, setLeftovers] = useState<GrantFailure[]>([])
  // Grants this edit already created, so a retry after a partial failure does not create them twice.
  const created = useRef(new Set<string>())
  // A value of the edited row stays offered even if no environment uses it any more.
  const labels = [...new Set([...knownLabels, ...rowValues(editing, 'label')])].sort()
  const environments = [...new Set([...environmentNames, ...rowValues(editing, 'environment')])]
  const scoped = !isGlobal(action)
  const otherLabelError = scoped && scope === 'labels' ? labelError(otherLabel) : undefined

  const labelValues = [...pickedLabels, ...(otherLabel && !otherLabelError ? [otherLabel] : [])]
  const values = scope === 'labels' ? labelValues : scope === 'environments' ? pickedEnvironments : []
  const needsValues = scoped && scope !== 'any'
  const canSubmit = !otherLabelError && (!needsValues || values.length > 0)

  const toggle = (list: string[], value: string) =>
    list.includes(value) ? list.filter((item) => item !== value) : [...list, value]

  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (!canSubmit) return
    const base: CreateGrantRequest = { group_id: group.id, action }
    if (scoped && folderId && hasFolderScope(action)) base.folder_id = Number(folderId)
    const items =
      !scoped || scope === 'any'
        ? [{ value: '', body: base }]
        : values.map((value) => ({
            value,
            body: scope === 'labels' ? { ...base, label: value } : { ...base, environment: value },
          }))
    if (editing) {
      saveEdit(editing, base, items)
      return
    }
    add.mutate(items, {
      onSuccess: ({ succeeded, failed }) => {
        setFailures(failed)
        setPickedLabels((current) => current.filter((value) => !succeeded.includes(value)))
        setPickedEnvironments((current) => current.filter((value) => !succeeded.includes(value)))
        if (succeeded.includes(otherLabel)) setOtherLabel('')
        if (failed.length === 0) setFolderId('')
      },
    })
  }

  const saveEdit = (
    row: GrantRow,
    base: CreateGrantRequest,
    items: { value: string; body: CreateGrantRequest }[],
  ) => {
    const sameBase = base.action === row.action && (base.folder_id ?? 0) === row.folderId
    const kindOf = (body: CreateGrantRequest) => (body.label ? 'label' : body.environment ? 'environment' : 'other')
    const wanted = new Set(items.map(({ value, body }) => itemKey(kindOf(body), value)))
    const existing = new Set(row.items.map((item) => itemKey(item.kind, item.value)))
    const creates = items.filter(({ value, body }) => {
      const key = itemKey(kindOf(body), value)
      if (sameBase && existing.has(key)) return false
      return !created.current.has(`${base.action}|${base.folder_id ?? 0}|${key}`)
    })
    const deletes = row.items
      .filter((item) => !sameBase || !wanted.has(itemKey(item.kind, item.value)))
      .map((item) => ({ value: item.value, id: item.id }))
    if (creates.length === 0 && deletes.length === 0) {
      onClose?.()
      return
    }
    edit.mutate(
      { creates, deletes },
      {
        onSuccess: ({ created: made, createFailed, deleteFailed }) => {
          for (const { value, body } of creates) {
            if (made.includes(value)) created.current.add(`${base.action}|${base.folder_id ?? 0}|${itemKey(kindOf(body), value)}`)
          }
          setFailures(createFailed)
          setLeftovers(deleteFailed)
          if (createFailed.length === 0 && deleteFailed.length === 0) onClose?.()
        },
      },
    )
  }

  return (
    <form
      className="groups-grant-form"
      onSubmit={submit}
      aria-label={editing ? `Edit grant of ${group.name}` : `Add grant to ${group.name}`}
    >
      <Field label="Action">
        <Select value={action} onChange={(event) => setAction(event.target.value as Action)}>
          {GRANTABLE_ACTIONS.map((value) => (
            <option key={value} value={value}>
              {ACTION_WORDS[value]}
            </option>
          ))}
        </Select>
      </Field>
      {scoped && (
        <>
          <div className="groups-scope" role="radiogroup" aria-label="Scope">
            {(
              [
                ['any', 'Any environment'],
                ['labels', 'Specific labels'],
                ['environments', 'Specific environments'],
              ] as const
            ).map(([kind, text]) => (
              <label key={kind} className="ui-check">
                <input type="radio" name={`scope-${group.id}`} checked={scope === kind} onChange={() => setScope(kind)} />
                <span>{text}</span>
              </label>
            ))}
            <p className="ui-field-hint">A grant has a label or an environment, not both. Tick several to add one grant for each.</p>
          </div>
          {scope === 'labels' && (
            <fieldset className="groups-choices" aria-label="Labels">
              {labels.map((value) => (
                <Checkbox
                  key={value}
                  label={value}
                  value={value}
                  checked={pickedLabels.includes(value)}
                  onChange={() => setPickedLabels((current) => toggle(current, value))}
                />
              ))}
              <Field label="Other label" error={otherLabelError}>
                <TextInput
                  value={otherLabel}
                  placeholder="A label no environment uses yet"
                  autoComplete="off"
                  onChange={(event) => setOtherLabel(event.target.value)}
                />
              </Field>
            </fieldset>
          )}
          {scope === 'environments' && (
            <fieldset className="groups-choices" aria-label="Environments">
              {environments.map((value) => (
                <Checkbox
                  key={value}
                  label={value}
                  value={value}
                  checked={pickedEnvironments.includes(value)}
                  onChange={() => setPickedEnvironments((current) => toggle(current, value))}
                />
              ))}
            </fieldset>
          )}
          {hasFolderScope(action) && (
            <Field label="Folder">
              <Select value={folderId} onChange={(event) => setFolderId(event.target.value)}>
                <option value="">Any folder</option>
                {folders.map((folder) => (
                  <option key={folder.id} value={folder.id}>
                    {folderText(folder)}
                  </option>
                ))}
              </Select>
            </Field>
          )}
        </>
      )}
      <Button type="submit" variant="primary" loading={add.isPending || edit.isPending} disabled={!canSubmit}>
        {editing ? 'Save changes' : 'Add grant'}
      </Button>
      {editing && (
        <Button type="button" onClick={onClose}>
          Cancel
        </Button>
      )}
      {!scoped && <p className="groups-hint">This action applies everywhere and has no scope.</p>}
      {failures.length > 0 && (
        <Note tone="error">
          {failures.length === 1 ? 'This grant was not added' : 'These grants were not added'}
          {editing ? ', so no old grant was removed.' : ' and stays selected.'} {describeFailures(failures)}
        </Note>
      )}
      {leftovers.length > 0 && (
        <Note tone="error">
          The new grants were added, but {leftovers.length === 1 ? 'this old grant is' : 'these old grants are'} still
          there. {describeFailures(leftovers)}
        </Note>
      )}
    </form>
  )
}

function MappingsCard({ mappings, groups }: { mappings: IdpMapping[]; groups: AdminGroup[] }) {
  const put = usePutMapping()
  const remove = useRemoveMapping()
  const [confirming, setConfirming] = useState<string | null>(null)
  const [idpGroup, setIdpGroup] = useState('')
  const [groupId, setGroupId] = useState('')
  const chosenGroup = groupId || String(groups[0]?.id ?? '')

  const submit = (event: FormEvent) => {
    event.preventDefault()
    put.mutate({ idpGroup: idpGroup.trim(), group_id: Number(chosenGroup) }, { onSuccess: () => setIdpGroup('') })
  }

  return (
    <Card flush className="groups-mappings">
      <div className="groups-mappings-head">
        <h2>Identity provider group mappings</h2>
        <p className="groups-hint">
          People who sign in with single sign-on join the Yumdrake group mapped to each group the identity provider
          reports.
        </p>
      </div>
      <DataTable
        label="Identity provider group mappings"
        rows={mappings}
        rowKey={(mapping) => mapping.idp_group}
        minWidth={480}
        empty={
          <EmptyState title="No identity provider groups are mapped">
            Add a mapping below so people land in the right group when they sign in.
          </EmptyState>
        }
        columns={[
          {
            key: 'idp',
            header: 'Identity provider group',
            className: 'mono',
            render: (mapping) => mapping.idp_group,
          },
          {
            key: 'group',
            header: 'Yumdrake group',
            render: (mapping) => (
              <Select
                size="sm"
                aria-label={`Yumdrake group for ${mapping.idp_group}`}
                value={String(mapping.group_id)}
                onChange={(event) =>
                  put.mutate({
                    idpGroup: mapping.idp_group,
                    group_id: Number(event.target.value),
                  })
                }
              >
                {groups.map((group) => (
                  <option key={group.id} value={group.id}>
                    {group.name}
                  </option>
                ))}
              </Select>
            ),
          },
          {
            key: 'remove',
            header: <span className="ui-visually-hidden">Remove</span>,
            className: 'groups-actions',
            render: (mapping) =>
              confirming === mapping.idp_group ? (
                <span className="groups-confirm">
                  <Button
                    size="sm"
                    variant="danger"
                    loading={remove.isPending}
                    onClick={() =>
                      remove.mutate(mapping.idp_group, {
                        onSettled: () => setConfirming(null),
                      })
                    }
                  >
                    Confirm remove
                  </Button>
                  <Button size="sm" onClick={() => setConfirming(null)}>
                    Keep mapping
                  </Button>
                </span>
              ) : (
                <Button size="sm" onClick={() => setConfirming(mapping.idp_group)}>
                  Remove mapping
                </Button>
              ),
          },
        ]}
      />
      <form className="groups-mapping-form" onSubmit={submit} aria-label="Add mapping">
        <Field label="Identity provider group">
          <TextInput value={idpGroup} onChange={(event) => setIdpGroup(event.target.value)} />
        </Field>
        <Field label="Yumdrake group">
          <Select value={chosenGroup} onChange={(event) => setGroupId(event.target.value)}>
            {groups.map((group) => (
              <option key={group.id} value={group.id}>
                {group.name}
              </option>
            ))}
          </Select>
        </Field>
        <Button
          type="submit"
          variant="primary"
          loading={put.isPending}
          disabled={idpGroup.trim() === '' || groups.length === 0}
        >
          Add mapping
        </Button>
      </form>
      {(put.error || remove.error) && <Note tone="error">{describeError(put.error ?? remove.error)}</Note>}
    </Card>
  )
}
