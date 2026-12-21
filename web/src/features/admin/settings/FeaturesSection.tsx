import { useState } from 'react'
import type { AssistantToolCategory } from '../../../api/types'
import { Card, Note, Switch, Tag } from '../../../ui'
import { S } from '../../assistant/strings'
import { ALWAYS_ON_TOOL, featureStatus, setCategoryOn, setFeatureOn, setToolOn } from './featureState'
import type { SectionProps } from './types'

const T = S.settings.features

/** A known id has a human name; an id the server adds later is drawn by its id. */
const nameOf = (names: Record<string, string>, id: string) => names[id] ?? id

function FeatureTable({ view, draft, update }: SectionProps) {
  const { catalogue } = view
  return (
    <Card flush className="settings-card settings-card-flush">
      <div className="settings-card-head">
        <h2 className="settings-h2">{T.title}</h2>
        <p className="settings-sub">{T.note}</p>
      </div>
      <div className="settings-scroll">
        <table className="settings-policy settings-features">
          <thead>
            <tr>
              <th scope="col">{T.colFeature}</th>
              <th scope="col">{T.colWhere}</th>
              <th scope="col">{T.colSlot}</th>
              <th scope="col">{T.colNeeds}</th>
              <th scope="col">{T.colStatus}</th>
              <th scope="col" aria-label={T.colSwitch} />
            </tr>
          </thead>
          <tbody>
            {catalogue.features.map((feature) => {
              const name = nameOf(T.featureNames, feature.id)
              const status = featureStatus(catalogue, draft.features, feature)
              return (
                <tr key={feature.id}>
                  <th scope="row">{name}</th>
                  <td>{T.featureWhere[feature.id] ?? T.unknown}</td>
                  <td>{T.featureSlots[feature.id] ?? T.unknown}</td>
                  <td>{feature.needs.length > 0 ? feature.needs.join(', ') : T.noNeeds}</td>
                  <td>
                    <Tag className="settings-feature-pill" data-state={status.state}>
                      {status.state === 'on' ? T.pillOn : status.state === 'off' ? T.pillOff : T.pillStopped(status.categories.map((id) => nameOf(T.categoryNames, id)), status.tools)}
                    </Tag>
                  </td>
                  <td>
                    <Switch
                      label={T.switchFor(name)}
                      checked={!draft.features.off.includes(feature.id)}
                      onChange={(on) => update((current) => ({ ...current, features: setFeatureOn(current.features, feature.id, on) }))}
                    />
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </Card>
  )
}

function CategoryItem({ category, draft, update }: { category: AssistantToolCategory } & Pick<SectionProps, 'draft' | 'update'>) {
  const [open, setOpen] = useState(false)
  const name = nameOf(T.categoryNames, category.id)
  const categoryOn = !draft.features.categories_off.includes(category.id)
  const toolOn = (tool: string) => !draft.features.tools_off.includes(tool)
  const working = category.tools.filter((tool) => categoryOn && toolOn(tool)).length
  const panelId = `settings-category-${category.id}`
  return (
    <li className="settings-category" data-open={open}>
      <div className="settings-category-head">
        <button type="button" className="settings-category-toggle" aria-expanded={open} aria-controls={panelId} onClick={() => setOpen(!open)}>
          <span aria-hidden="true" className="settings-category-chevron" />
          <span className="settings-category-name">{name}</span>
          <span className="settings-sub">{T.toolCount(working, category.tools.length)}</span>
          {!categoryOn && <Tag>{T.categoryOffTag}</Tag>}
        </button>
        <Switch
          label={T.categorySwitch(name)}
          checked={categoryOn}
          onChange={(on) => update((current) => ({ ...current, features: setCategoryOn(current.features, category.id, on) }))}
        />
      </div>
      {open && (
        <ul id={panelId} className="settings-tools" data-category-off={!categoryOn}>
          {category.tools.map((tool) => (
            <li key={tool}>
              <code>{tool}</code>
              {tool === ALWAYS_ON_TOOL ? (
                <Switch label={T.toolSwitch(tool)} checked disabled onChange={() => {}} />
              ) : (
                <Switch
                  label={T.toolSwitch(tool)}
                  checked={toolOn(tool)}
                  onChange={(on) => update((current) => ({ ...current, features: setToolOn(current.features, tool, on) }))}
                />
              )}
            </li>
          ))}
        </ul>
      )}
    </li>
  )
}

export function FeaturesSection(props: SectionProps) {
  const { view, draft, update } = props
  const listed = view.catalogue.categories.some((category) => category.tools.includes(ALWAYS_ON_TOOL))
  return (
    <>
      <Note tone="warning">{T.warning}</Note>
      <FeatureTable {...props} />
      <Card className="settings-card">
        <div>
          <h2 className="settings-h2">{T.toolsTitle}</h2>
          <p className="settings-sub">{T.toolsNote}</p>
        </div>
        <ul className="settings-categories">
          {view.catalogue.categories.map((category) => (
            <CategoryItem key={category.id} category={category} draft={draft} update={update} />
          ))}
          {!listed && (
            <li className="settings-category">
              <div className="settings-category-head">
                <span className="settings-category-name">
                  <code>{ALWAYS_ON_TOOL}</code> <span className="settings-sub">{T.alwaysOn}</span>
                </span>
                <Switch label={T.toolSwitch(ALWAYS_ON_TOOL)} checked disabled onChange={() => {}} />
              </div>
              <p className="settings-sub settings-category-note">{T.alwaysOnNote}</p>
            </li>
          )}
        </ul>
      </Card>
    </>
  )
}
