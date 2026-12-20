import type { ReactNode } from 'react'
import type { AssistantSettings } from '../../api/types'
import { Segmented, Switch } from '../../ui'
import { S } from '../assistant/strings'

type LabelPolicy = AssistantSettings['policy']['default']
type Policy = AssistantSettings['policy']

export interface AssistantPolicyTableProps {
  labels: string[]
  policy: Policy
  provider: string
  onChange(policy: Policy): void
  disabled?: boolean
  /** The environments that carry each label; a label without an entry shows no count. */
  environments?: Record<string, string[]>
}

const SEND_WORDS: Record<LabelPolicy['send'], string> = {
  bedrock_only: S.admin.bedrockOnly,
  any: S.admin.anyProvider,
  none: S.admin.nothing,
}

const SEND_OPTIONS = (Object.keys(SEND_WORDS) as LabelPolicy['send'][]).map((send) => ({ value: send, label: SEND_WORDS[send] }))

function forbidsProvider(send: LabelPolicy['send'], provider: string): boolean {
  return send === 'none' || (send === 'bedrock_only' && provider !== 'bedrock')
}

export function AssistantPolicyTable({ labels, policy, provider, onChange, disabled, environments }: AssistantPolicyTableProps) {
  const inInventory = [...labels].sort()
  const leftInventory = Object.keys(policy.labels)
    .filter((label) => !labels.includes(label))
    .sort()

  const rowPolicy = (label: string): LabelPolicy => policy.labels[label] ?? policy.default

  const changeLabel = (label: string, patch: Partial<LabelPolicy>) =>
    onChange({ ...policy, labels: { ...policy.labels, [label]: { ...rowPolicy(label), ...patch } } })

  const changeDefault = (patch: Partial<LabelPolicy>) => onChange({ ...policy, default: { ...policy.default, ...patch } })

  const renderRow = (
    name: string,
    current: LabelPolicy,
    change: (patch: Partial<LabelPolicy>) => void,
    envCount: ReactNode,
    note?: ReactNode,
  ) => (
    <tr key={name}>
      <th scope="row">
        <span className="mono">{name}</span>
        {note}
      </th>
      <td className="settings-envs">{envCount}</td>
      <td>
        <Segmented
          label={name}
          options={SEND_OPTIONS}
          value={current.send}
          onChange={(send) => !disabled && change({ send: send as LabelPolicy['send'] })}
        />
      </td>
      <td>
        <Switch
          label={S.admin.redactValuesFor(name)}
          checked={current.redact}
          disabled={disabled}
          onChange={(redact) => change({ redact })}
        />
      </td>
    </tr>
  )

  return (
    <table className="settings-policy">
      <thead>
        <tr>
          <th scope="col">{S.settings.policyColLabel}</th>
          <th scope="col">{S.settings.policyColEnvironments}</th>
          <th scope="col">{S.settings.policyColMay}</th>
          <th scope="col">{S.admin.redactValues}</th>
        </tr>
      </thead>
      <tbody>
        {inInventory.map((label) => {
          const current = rowPolicy(label)
          const note = forbidsProvider(current.send, provider) ? <p className="settings-sub">{S.policyWontRead(label)}</p> : undefined
          return renderRow(label, current, (patch) => changeLabel(label, patch), environments?.[label]?.length, note)
        })}
        {leftInventory.map((label) =>
          renderRow(label, rowPolicy(label), (patch) => changeLabel(label, patch), undefined, <span className="settings-sub"> {S.notInInventory}</span>),
        )}
        {renderRow(
          S.admin.anyOtherLabel,
          policy.default,
          changeDefault,
          undefined,
          forbidsProvider(policy.default.send, provider) ? <p className="settings-sub">{S.policyWontRead(S.admin.anyOtherLabel)}</p> : undefined,
        )}
      </tbody>
    </table>
  )
}
