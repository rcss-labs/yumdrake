import { guideDocs, referenceDocs, type GuideDoc, type ReferenceDoc } from './documents'

// Search runs in the browser over the text of the documents. Words are matched as plain text: no part of what
// the person types is ever read as a pattern.

/** 0: the words are in the title or id; 1: in the summary or headings too; 2: they need the body text. */
export type Tier = 0 | 1 | 2

export interface GuideHit {
  guide: GuideDoc
  tier: Tier
}
export interface ReferenceHit {
  entry: ReferenceDoc
  tier: Tier
}

export function searchWords(text: string): string[] {
  return text.toLowerCase().split(/\s+/).filter((word) => word !== '')
}

interface Indexed<T> {
  item: T
  first: string
  second: string
  all: string
}

const guideIndex: Indexed<GuideDoc>[] = guideDocs.map((guide) => {
  const first = guide.title.toLowerCase()
  const second = `${first}\n${guide.summary}\n${guide.headings.map((heading) => heading.text).join('\n')}`.toLowerCase()
  return { item: guide, first, second, all: `${second}\n${guide.source.toLowerCase()}` }
})

const referenceIndex: Indexed<ReferenceDoc>[] = referenceDocs.map((entry) => {
  const first = entry.id.toLowerCase()
  const second = `${first}\n${entry.summary}`.toLowerCase()
  return { item: entry, first, second, all: `${second}\n${entry.text.toLowerCase()}` }
})

function rank<T>(index: Indexed<T>[], words: string[]): { item: T; tier: Tier }[] {
  if (words.length === 0) return []
  const hits: { item: T; tier: Tier }[] = []
  for (const entry of index) {
    const tier: Tier | undefined = words.every((word) => entry.first.includes(word))
      ? 0
      : words.every((word) => entry.second.includes(word))
        ? 1
        : words.every((word) => entry.all.includes(word))
          ? 2
          : undefined
    if (tier !== undefined) hits.push({ item: entry.item, tier })
  }
  // Array.prototype.sort is stable: equal tiers keep catalog order.
  return hits.sort((a, b) => a.tier - b.tier)
}

export function searchGuides(text: string): GuideHit[] {
  return rank(guideIndex, searchWords(text)).map(({ item, tier }) => ({ guide: item, tier }))
}

export function searchReference(text: string): ReferenceHit[] {
  return rank(referenceIndex, searchWords(text)).map(({ item, tier }) => ({ entry: item, tier }))
}
