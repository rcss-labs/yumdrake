import { Link, Navigate, useLocation, useSearchParams } from 'react-router-dom'
import { groups, isRecent } from '../../docs/catalog'
import { guideDocs, type GuideDoc } from '../../docs/documents'
import { NewTag, useSlashFocus } from '../../docs/DocsParts'
import { searchGuides, searchReference } from '../../docs/search'
import { Button, EmptyState, SearchBox } from '../../ui'
import './howto.css'

const searchBoxId = 'howto-search'
const recentLimit = 8

function plural(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`
}

function GuideRow({ guide, showNew }: { guide: GuideDoc; showNew: boolean }) {
  return (
    <Link className="docs-row" to={`/how-to/${guide.slug}`}>
      <span className="docs-row-title">
        {guide.title}
        {showNew && <NewTag />}
      </span>
      <span className="docs-row-summary">{guide.summary}</span>
    </Link>
  )
}

/** The guides home: find a guide by task, by group or by search. */
export function HowToPage() {
  const { hash } = useLocation()
  const [params, setParams] = useSearchParams()
  useSlashFocus(searchBoxId)
  const today = new Date()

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

  const guideHits = searching ? searchGuides(text) : []
  const referenceHits = searching ? searchReference(text) : []
  const tierOf = new Map(guideHits.map((hit) => [hit.guide.slug, hit.tier]))
  const visibleGroups = groups
    .filter((group) => chosen === undefined || group.id === chosen)
    .map((group) => {
      const inGroup = guideDocs.filter((guide) => guide.group === group.id && (!searching || tierOf.has(guide.slug)))
      // Within a group the better matches come first; ties keep catalog order.
      return { group, guides: searching ? [...inGroup].sort((a, b) => (tierOf.get(a.slug) ?? 0) - (tierOf.get(b.slug) ?? 0)) : inGroup }
    })
    .filter(({ guides }) => guides.length > 0)
  if (searching) {
    visibleGroups.sort((a, b) => Math.min(...a.guides.map((g) => tierOf.get(g.slug) ?? 2)) - Math.min(...b.guides.map((g) => tierOf.get(g.slug) ?? 2)))
  }
  const shownCount = visibleGroups.reduce((count, { guides }) => count + guides.length, 0)

  const recent = [...guideDocs]
    .filter((guide) => isRecent(guide.added, today))
    .sort((a, b) => b.added.localeCompare(a.added))
    .slice(0, recentLimit)
  const showRecent = !searching && chosen === undefined && recent.length > 0
  const nothing = searching && shownCount === 0 && referenceHits.length === 0

  return (
    <div className="docs-page">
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
      <div className="docs-chips" role="group" aria-label="Show guides of">
        {[{ id: undefined, name: 'Everything' }, ...groups].map((group) => (
          <button
            key={group.id ?? 'all'}
            type="button"
            className="docs-chip"
            aria-pressed={chosen === group.id}
            onClick={() => update({ group: group.id }, false)}
          >
            {group.name}
          </button>
        ))}
      </div>
      <p role="status" className="docs-status">
        {searching
          ? `${plural(shownCount, 'guide', 'guides')} and ${plural(referenceHits.length, 'step or block', 'steps and blocks')} match "${text.trim()}"`
          : ''}
      </p>

      {showRecent && (
        <section className="docs-recent" aria-labelledby="howto-recent">
          <h2 id="howto-recent" className="docs-h2">
            Recently added
          </h2>
          <div className="docs-cards">
            {recent.map((guide) => (
              <Link key={guide.slug} className="docs-card" to={`/how-to/${guide.slug}`}>
                <NewTag />
                <span className="docs-row-title">{guide.title}</span>
                <span className="docs-row-summary">{guide.summary}</span>
              </Link>
            ))}
          </div>
        </section>
      )}

      {nothing ? (
        <EmptyState
          title={`Nothing matches "${text.trim()}"`}
          action={
            <Button onClick={() => update({ q: '' }, false)}>Clear the search</Button>
          }
        >
          Try one word, or the name of a step such as ecs-deploy.
        </EmptyState>
      ) : (
        <div className="docs-groups">
          {visibleGroups.map(({ group, guides }) => (
            <section key={group.id} className="docs-group" aria-labelledby={`howto-group-${group.id}`}>
              <h2 id={`howto-group-${group.id}`} className="docs-h2">
                {group.name}
              </h2>
              <p className="docs-hint">{group.hint}</p>
              {guides.map((guide) => (
                <GuideRow key={guide.slug} guide={guide} showNew={isRecent(guide.added, today)} />
              ))}
            </section>
          ))}
        </div>
      )}

      {referenceHits.length > 0 && (
        <section className="docs-steps" aria-labelledby="howto-steps">
          <h2 id="howto-steps" className="docs-h2">
            Steps and blocks
          </h2>
          <div className="docs-chiplist">
            {referenceHits.map(({ entry }) => (
              <Link key={entry.id} className="docs-idchip" to={`/reference/${entry.id}`}>
                {entry.id}
              </Link>
            ))}
          </div>
        </section>
      )}
    </div>
  )
}
