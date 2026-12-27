import { Link, Navigate, useLocation, useSearchParams } from 'react-router-dom'
import { groups, isRecent } from '../../docs/catalog'
import { guideDocs, type GuideDoc } from '../../docs/documents'
import { NewTag, shortDate, useSlashFocus } from '../../docs/DocsParts'
import { searchGuides, searchReference } from '../../docs/search'
import { Button, EmptyState, SearchBox, SectionControls, applyListView, useListView, type ListField, type SectionChoice } from '../../ui'
import './howto.css'

const guideFields: ListField<GuideDoc>[] = [
  { key: 'order', label: 'As in the catalog', kind: 'order', sort: (guide) => guideDocs.indexOf(guide) },
  { key: 'title', label: 'Title', sort: (guide) => guide.title },
  { key: 'added', label: 'Added', kind: 'time', time: (guide) => guide.added, sort: (guide) => guide.added },
]
const catalogOrder = { key: 'order', direction: 'asc' } as const

const searchBoxId = 'howto-search'
const newestLimit = 6

function plural(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`
}

function GuideRow({ guide, showNew }: { guide: GuideDoc; showNew: boolean }) {
  return (
    <li>
      <Link className="dh-row" to={`/how-to/${guide.slug}`}>
        <span className="dh-rt">
          {guide.title}
          {showNew && <NewTag />}
        </span>
        <span className="dh-rs">{guide.summary}</span>
      </Link>
    </li>
  )
}

/** The guides home: find a guide by task, by group or by search. */
export function HowToPage() {
  const { hash } = useLocation()
  const [params, setParams] = useSearchParams()
  useSlashFocus(searchBoxId)
  const today = new Date()
  const list = useListView({ fields: guideFields, defaultSort: catalogOrder, prefix: 'guides-' })

  const text = params.get('q') ?? ''
  const searching = text.trim() !== ''
  const chosen = groups.find((group) => group.id === params.get('group'))?.id

  // The screen used to be one document: an address with only a #heading belongs to the YAML guide.
  if (hash.length > 1) return <Navigate to={`/how-to/write-the-yaml-files${hash}`} replace />

  function update(change: { q?: string; group?: string | undefined }, replace: boolean) {
    const next = new URLSearchParams(params)
    if ('q' in change) {
      if (change.q) next.set('q', change.q)
      else next.delete('q')
    }
    if ('group' in change) {
      if (change.group) next.set('group', change.group)
      else next.delete('group')
    }
    setParams(next, { replace })
  }

  const ownSort = list.view.sort.key !== catalogOrder.key || list.view.sort.direction !== catalogOrder.direction
  const narrowedBy = Object.values(list.view.filters).flat().length > 0
  const choice: SectionChoice = { filters: list.view.filters, sort: list.view.sort }
  const guideHits = searching ? searchGuides(text) : []
  const referenceHits = searching ? searchReference(text) : []
  const tierOf = new Map(guideHits.map((hit) => [hit.guide.slug, hit.tier]))
  // The guides the group and the search leave: what the filters narrow, and what their choices are counted in.
  const inScope = guideDocs.filter((guide) => (chosen === undefined || guide.group === chosen) && (!searching || tierOf.has(guide.slug)))
  const visibleGroups = groups
    .filter((group) => chosen === undefined || group.id === chosen)
    .map((group) => {
      const inGroup = inScope.filter((guide) => guide.group === group.id)
      const narrowed = applyListView(inGroup, guideFields, { q: '', filters: list.view.filters, sort: list.view.sort })
      // Within a group the better matches come first unless a sort is chosen; ties keep catalog order.
      return { group, guides: searching && !ownSort ? [...narrowed].sort((a, b) => (tierOf.get(a.slug) ?? 0) - (tierOf.get(b.slug) ?? 0)) : narrowed }
    })
    .filter(({ guides }) => guides.length > 0)
  if (searching) {
    visibleGroups.sort((a, b) => Math.min(...a.guides.map((g) => tierOf.get(g.slug) ?? 2)) - Math.min(...b.guides.map((g) => tierOf.get(g.slug) ?? 2)))
  }
  const shownCount = visibleGroups.reduce((count, { guides }) => count + guides.length, 0)

  const newest = [...guideDocs].sort((a, b) => b.added.localeCompare(a.added)).slice(0, newestLimit)
  const startGuides = guideDocs.filter((guide) => guide.group === 'start')
  const showIntro = !searching && chosen === undefined
  // The search found nothing (in this group); the filters did not remove anything.
  const nothing = searching && inScope.length === 0 && referenceHits.length === 0
  const filteredOut = !nothing && narrowedBy && shownCount === 0
  const groupButtons = [{ id: undefined, name: 'Everything', count: guideDocs.length }, ...groups.map((group) => ({ ...group, count: guideDocs.filter((guide) => guide.group === group.id).length }))]

  return (
    <div className="docs-page">
      <div className="docs-wrap">
        <h1 className="docs-title">What do you want to do?</h1>
        <p className="docs-lead">Every guide starts from a task. The steps and blocks of the YAML files are one click away from each of them.</p>
        <SearchBox
          id={searchBoxId}
          className="docs-search"
          label="Search guides, steps and blocks"
          placeholder="Search guides, steps and blocks, for example: trigger, restore, run-job"
          value={text}
          onChange={(value) => update({ q: value }, true)}
        />
        <p role="status" className="docs-status">
          {searching
            ? `${plural(shownCount, 'guide', 'guides')} and ${plural(referenceHits.length, 'step or block', 'steps and blocks')} match "${text.trim()}"`
            : ''}
        </p>

        <div className="dh-controls">
          <SectionControls
            name="guides"
            fields={guideFields}
            rows={inScope}
            choice={choice}
            onChange={(next) => list.setView({ q: '', filters: next?.filters ?? {}, sort: next?.sort ?? catalogOrder })}
          />
        </div>

        <div className="dh-home">
          <div className="dh-groups" role="group" aria-label="Show guides of">
            <p className="dh-groups-head" aria-hidden="true">
              Groups
            </p>
            {groupButtons.map((group) => (
              <button
                key={group.id ?? 'all'}
                type="button"
                className="dh-group"
                aria-pressed={chosen === group.id}
                onClick={() => update({ group: group.id }, false)}
              >
                <span>{group.name}</span>
                <span className="dh-n">{group.count}</span>
              </button>
            ))}
          </div>

          <div className="dh-content">
            {showIntro && (
              <>
                <section aria-labelledby="howto-start">
                  <div className="dh-sechead">
                    <div>
                      <h2 id="howto-start" className="dh-h2">
                        New to Yumdrake? Start here
                      </h2>
                      <p className="dh-hint">{`${plural(startGuides.length, 'guide', 'guides')}, in order, from an empty repository to your first run.`}</p>
                    </div>
                  </div>
                  <ol className="dh-path">
                    {startGuides.map((guide, index) => (
                      <li key={guide.slug}>
                        <Link className="dh-step" to={`/how-to/${guide.slug}`}>
                          <span className="dh-stepn" aria-hidden="true">
                            {index + 1}
                          </span>
                          <span className="dh-rt">{guide.title}</span>
                          <span className="dh-rs">{guide.summary}</span>
                        </Link>
                      </li>
                    ))}
                  </ol>
                </section>

                <section aria-labelledby="howto-new">
                  <div className="dh-sechead">
                    <div>
                      <h2 id="howto-new" className="dh-h2">
                        New this month
                      </h2>
                      <p className="dh-hint">The latest guides, newest first.</p>
                    </div>
                  </div>
                  <ul className="dh-list dh-recent">
                    {newest.map((guide) => (
                      <li key={guide.slug}>
                        <Link className="dh-row" to={`/how-to/${guide.slug}`}>
                          <span className="dh-rtop">
                            <span className="dh-rt">{guide.title}</span>
                            <span className="dh-date">{shortDate(guide.added)}</span>
                          </span>
                          <span className="dh-rs">{guide.summary}</span>
                        </Link>
                      </li>
                    ))}
                  </ul>
                </section>
              </>
            )}

            {nothing ? (
              <EmptyState title={`Nothing matches "${text.trim()}"`} action={<Button onClick={() => update({ q: '' }, false)}>Clear the search</Button>}>
                Try one word, or the name of a step such as ecs-deploy.
              </EmptyState>
            ) : filteredOut ? (
              <EmptyState title="No guide matches the filters" action={<Button onClick={() => list.reset()}>Clear the filters</Button>}>
                Guides of every group are hidden by the filter on when they were added.
              </EmptyState>
            ) : (
              visibleGroups.map(({ group, guides }) => (
                <section key={group.id} aria-labelledby={`howto-group-${group.id}`}>
                  <div className="dh-sechead">
                    <div>
                      <h2 id={`howto-group-${group.id}`} className="dh-h2">
                        {group.name}
                      </h2>
                      <p className="dh-hint">{group.hint}</p>
                    </div>
                    <span className="dh-count">{plural(guides.length, 'guide', 'guides')}</span>
                  </div>
                  <ul className="dh-list">
                    {guides.map((guide) => (
                      <GuideRow key={guide.slug} guide={guide} showNew={isRecent(guide.added, today)} />
                    ))}
                  </ul>
                </section>
              ))
            )}

            {referenceHits.length > 0 && (
              <section aria-labelledby="howto-steps">
                <div className="dh-sechead">
                  <h2 id="howto-steps" className="dh-h2">
                    Steps and blocks
                  </h2>
                  <span className="dh-count">{plural(referenceHits.length, 'match', 'matches')}</span>
                </div>
                <div className="docs-chiplist dh-steps-matches">
                  {referenceHits.map(({ entry }) => (
                    <Link key={entry.id} className="docs-idchip" to={`/reference/${entry.id}`}>
                      {entry.id}
                    </Link>
                  ))}
                </div>
              </section>
            )}
          </div>
        </div>
      </div>
    </div>
  )
}
