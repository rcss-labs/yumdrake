import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'

// The assistant screens fill the window: a person on a wide screen sees no dead band beside the content.
const here = __dirname
const cssFiles = [
  ...readdirSync(here).filter((name) => /^assistant.*\.css$/.test(name)).map((name) => join(here, name)),
  ...readdirSync(join(here, 'settings')).filter((name) => name.endsWith('.css')).map((name) => join(here, 'settings', name)),
]

/** The CSS with every @media block removed (those may narrow things for small windows). */
function outsideMedia(css: string): string {
  let out = ''
  let depth = 0
  let inMedia = false
  let mediaDepth = 0
  for (let i = 0; i < css.length; i += 1) {
    if (!inMedia && css.startsWith('@media', i)) {
      inMedia = true
      mediaDepth = depth
    }
    const char = css[i]
    if (char === '{') depth += 1
    if (!inMedia) out += char
    if (char === '}') {
      depth -= 1
      if (inMedia && depth === mediaDepth) inMedia = false
    }
  }
  return out
}

describe('the assistant admin styles', () => {
  it('finds the stylesheets it guards', () => {
    expect(cssFiles.length).toBeGreaterThanOrEqual(3)
  })

  for (const file of cssFiles) {
    it(`${file.slice(here.length + 1)} sets no fixed maximum width`, () => {
      const css = outsideMedia(readFileSync(file, 'utf8'))
      const caps = css.match(/max-width:\s*[\d.]+(rem|px|ch|em)/g) ?? []
      expect(caps).toEqual([])
    })
  }
})
