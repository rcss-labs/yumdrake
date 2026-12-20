import { Link } from 'react-router-dom'
import { Card, ChoiceCards, Tag } from '../../../ui'
import { S } from '../../assistant/strings'
import type { SectionProps } from './types'

export function AccessSection({ view, draft, update }: SectionProps) {
  const { groups, granted_people: people } = view.access
  return (
    <Card className="settings-card">
      <div>
        <h2 className="settings-h2">{S.settings.accessTitle}</h2>
        <p className="settings-sub">{S.settings.accessNote}</p>
      </div>
      <ChoiceCards
        label={S.settings.accessTitle}
        value={draft.level}
        onChange={(level) => update((current) => ({ ...current, level: level as typeof current.level }))}
        options={(['explain', 'suggest'] as const).map((level) => ({
          value: level,
          title: S.settings.ceilings[level].title,
          description: S.settings.ceilings[level].note,
        }))}
      />
      <div className="settings-who">
        <p className="settings-label">{S.settings.whoMayUse}</p>
        <div className="settings-chips">
          {groups.map((group) => (
            <Tag key={group.group_id}>{S.settings.groupChip(group.name, group.members)}</Tag>
          ))}
          <Link className="settings-link-button" to="/admin/groups">
            {S.settings.addGroup}
          </Link>
        </div>
        <p className="settings-sub">{groups.length === 0 ? S.settings.noGroups : S.settings.peopleThroughGroups(people)}</p>
      </div>
    </Card>
  )
}
