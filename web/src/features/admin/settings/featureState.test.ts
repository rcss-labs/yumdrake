import { describe, expect, it } from 'vitest'
import type { AssistantCatalogue, AssistantFeatures } from '../../../api/types'
import { countOn, featureStatus, setCategoryOn, setToolOn, toolsOff } from './featureState'

const catalogue: AssistantCatalogue = {
  features: [
    { id: 'ask', needs: [] },
    { id: 'plan_summary', needs: ['get_run', 'get_plan'] },
  ],
  categories: [
    { id: 'runs', tools: ['list_runs', 'get_run', 'get_plan'] },
    { id: 'identity', tools: ['whoami', 'get_job'] },
  ],
}
const none: AssistantFeatures = { off: [], categories_off: [], tools_off: [] }

describe('featureStatus', () => {
  it('is on when nothing is switched off', () => {
    expect(featureStatus(catalogue, none, catalogue.features[1]!)).toEqual({ state: 'on' })
  })
  it('is off when the feature is switched off, even if its tools are off too', () => {
    const f = { ...none, off: ['plan_summary'], tools_off: ['get_plan'] }
    expect(featureStatus(catalogue, f, catalogue.features[1]!)).toEqual({ state: 'off' })
  })
  it('is stopped, naming the tool, when a tool it needs is off, also through a category', () => {
    expect(featureStatus(catalogue, { ...none, tools_off: ['get_plan'] }, catalogue.features[1]!)).toEqual({ state: 'stopped', missing: ['get_plan'], categories: [], tools: ['get_plan'] })
    expect(featureStatus(catalogue, { ...none, categories_off: ['runs'] }, catalogue.features[1]!)).toEqual({ state: 'stopped', missing: ['get_run', 'get_plan'], categories: ['runs'], tools: [] })
  })
  it('names the off category once, and a tool only when its own switch is the cause', () => {
    const f = { ...none, categories_off: ['runs'], tools_off: ['get_plan', 'get_job'] }
    const both: AssistantCatalogue = { ...catalogue, features: [{ id: 'x', needs: ['get_run', 'get_plan', 'get_job'] }] }
    expect(featureStatus(both, f, both.features[0]!)).toMatchObject({ state: 'stopped', categories: ['runs'], tools: ['get_job'] })
  })
})

describe('toolsOff', () => {
  it('never includes whoami', () => {
    expect([...toolsOff(catalogue, { ...none, categories_off: ['identity'], tools_off: ['whoami'] })]).toEqual(['get_job'])
  })
})

describe('the switches', () => {
  it('a category switch leaves tools_off alone, in both directions', () => {
    const start = { ...none, tools_off: ['get_plan'] }
    const off = setCategoryOn(start, 'runs', false)
    expect(off).toEqual({ off: [], categories_off: ['runs'], tools_off: ['get_plan'] })
    expect(setCategoryOn(off, 'runs', true)).toEqual(start)
  })
  it('keeps lists sorted so switching off and on again is no change', () => {
    const f = setToolOn(setToolOn(none, 'list_runs', false), 'get_plan', false)
    expect(f.tools_off).toEqual(['get_plan', 'list_runs'])
    expect(setToolOn(setToolOn(f, 'get_plan', true), 'list_runs', true)).toEqual(none)
  })
})

describe('countOn', () => {
  it('counts working features and tools that are not off', () => {
    expect(countOn(catalogue, { ...none, tools_off: ['get_plan'] })).toEqual({ features: 1, featuresTotal: 2, tools: 4, toolsTotal: 5 })
  })
})
