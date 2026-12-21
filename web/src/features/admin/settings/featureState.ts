import type { AssistantCatalogue, AssistantFeatureEntry, AssistantFeatures } from '../../../api/types'

/** whoami is always on: every answer depends on it, and the server never turns it off. */
export const ALWAYS_ON_TOOL = 'whoami'

/** A stopped feature names what to turn back on: the off categories that hold a tool it needs, and the needed tools whose own switch is off (inside a category that is on). */
export type FeatureStatus = { state: 'on' } | { state: 'off' } | { state: 'stopped'; missing: string[]; categories: string[]; tools: string[] }

/** The tools the settings turn off: those listed and those of a category that is off. The server also turns off tools built on an off tool (diff_runs); the catalogue does not list those. */
export function toolsOff(catalogue: AssistantCatalogue, features: AssistantFeatures): Set<string> {
  const off = new Set(features.tools_off)
  for (const category of catalogue.categories) {
    if (features.categories_off.includes(category.id)) category.tools.forEach((tool) => off.add(tool))
  }
  off.delete(ALWAYS_ON_TOOL)
  return off
}

/** Mirror of the server's FeatureState: off when switched off, stopped when a tool it needs is off, else on. */
export function featureStatus(catalogue: AssistantCatalogue, features: AssistantFeatures, feature: AssistantFeatureEntry): FeatureStatus {
  if (features.off.includes(feature.id)) return { state: 'off' }
  const off = toolsOff(catalogue, features)
  const missing = feature.needs.filter((tool) => off.has(tool))
  if (missing.length === 0) return { state: 'on' }
  const offCategories = catalogue.categories.filter((category) => features.categories_off.includes(category.id))
  const categories = offCategories.filter((category) => category.tools.some((tool) => missing.includes(tool))).map((category) => category.id)
  const tools = missing.filter((tool) => !offCategories.some((category) => category.tools.includes(tool)))
  return { state: 'stopped', missing, categories, tools }
}

/** Every tool of every category once, in catalogue order. */
export function allTools(catalogue: AssistantCatalogue): string[] {
  return [...new Set(catalogue.categories.flatMap((category) => category.tools))]
}

/** "N of M features · X of Y tools": what is on and working, and the tools not turned off. */
export function countOn(catalogue: AssistantCatalogue, features: AssistantFeatures): { features: number; featuresTotal: number; tools: number; toolsTotal: number } {
  const tools = allTools(catalogue)
  const off = toolsOff(catalogue, features)
  return {
    features: catalogue.features.filter((feature) => featureStatus(catalogue, features, feature).state === 'on').length,
    featuresTotal: catalogue.features.length,
    tools: tools.filter((tool) => !off.has(tool)).length,
    toolsTotal: tools.length,
  }
}

const withMember = (list: string[], id: string, member: boolean): string[] => {
  const rest = list.filter((entry) => entry !== id)
  return (member ? [...rest, id] : rest).sort()
}

export const setFeatureOn = (features: AssistantFeatures, id: string, on: boolean): AssistantFeatures => ({ ...features, off: withMember(features.off, id, !on) })

/** Turning a category off or on leaves the per-tool switches as they are. */
export const setCategoryOn = (features: AssistantFeatures, id: string, on: boolean): AssistantFeatures => ({ ...features, categories_off: withMember(features.categories_off, id, !on) })

export const setToolOn = (features: AssistantFeatures, tool: string, on: boolean): AssistantFeatures => ({ ...features, tools_off: withMember(features.tools_off, tool, !on) })
