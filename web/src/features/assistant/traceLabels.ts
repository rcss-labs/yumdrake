// The "what it read" lines of an answer: friendly sentences for the tools the assistant has, the raw call for any it
// does not, and the one-line summary of the whole trace.
import type { AssistantToolStatus } from '../../api/types'

export interface TraceTool {
  name: string
  args: string
  status?: AssistantToolStatus
}

function parseArgs(args: string): Record<string, unknown> {
  try {
    const parsed: unknown = JSON.parse(args)
    return typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : {}
  } catch {
    return {}
  }
}

function idOf(values: Record<string, unknown>, key: string): number | undefined {
  const value = values[key]
  if (typeof value === 'string' && /^\d+$/.test(value)) return Number(value)
  return typeof value === 'number' && Number.isInteger(value) ? value : undefined
}

/** What one tool call was, in the words of the person: "Read run #4821". A tool this does not know shows as the raw call. */
export function traceStepLabel(tool: TraceTool): string {
  const values = parseArgs(tool.args)
  const run = idOf(values, 'run_id')
  const job = idOf(values, 'job_id')
  switch (tool.name) {
    case 'get_run':
      return run === undefined ? 'Read a run' : `Read run #${run}`
    case 'get_run_log':
      return run === undefined ? 'Read a run log' : `Read the log of run #${run}`
    case 'get_plan':
      return run === undefined ? 'Read a plan' : `Read the plan of run #${run}`
    case 'list_runs':
      return 'Looked through recent runs'
    case 'diff_runs':
      return 'Compared two runs'
    case 'get_job':
      return job === undefined ? 'Read a job' : `Read job #${job}`
    case 'get_job_versions':
      return job === undefined ? 'Read the versions of a job' : `Read the versions of job #${job}`
    case 'get_job_triggers':
      return job === undefined ? 'Read the triggers of a job' : `Read the triggers of job #${job}`
    case 'list_jobs':
      return 'Listed the jobs'
    case 'search_docs':
      return 'Searched the docs'
    case 'read_doc':
      return 'Read a guide'
    case 'get_inventory':
      return 'Read the inventory'
    case 'get_service':
      return typeof values.name === 'string' && values.name !== '' ? `Read service ${values.name}` : 'Read a service'
    case 'get_audit':
      return 'Read the audit log'
    case 'list_approvals':
      return 'Read the approvals'
    case 'get_queue':
      return 'Read the queue'
    case 'get_run_blockers':
      return run === undefined ? 'Checked what a run is waiting for' : `Checked what run #${run} is waiting for`
    case 'list_freezes':
      return 'Read the freezes'
    case 'list_schedules':
    case 'get_schedule':
      return 'Read the schedules'
    case 'get_overview':
      return 'Read the overview'
    case 'get_running_versions':
      return 'Read the running versions'
    case 'whoami':
      return 'Checked who you are'
    case 'propose_action':
      return 'Prepared an action'
    default:
      return `${tool.name} ${tool.args}`.trim()
  }
}

const plural = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`

/** The line on the trace button: "Read 3 sources · 1 hidden by policy", or the step in progress while the answer streams. */
export function traceSummary(tools: TraceTool[], streaming: boolean): string {
  if (streaming) {
    const latest = tools[tools.length - 1]
    return latest ? `${traceStepLabel(latest)}…` : 'Thinking…'
  }
  const count = (status: AssistantToolStatus) => tools.filter((tool) => (tool.status ?? 'ok') === status).length
  const parts = [`Read ${plural(count('ok'), 'source', 'sources')}`]
  if (count('policy') > 0) parts.push(`${count('policy')} hidden by policy`)
  if (count('denied') > 0) parts.push(`${count('denied')} not allowed`)
  if (count('error') > 0) parts.push(`${count('error')} failed`)
  return parts.join(' · ')
}

const familyNames: Record<string, string> = { fable: 'Fable', opus: 'Opus', sonnet: 'Sonnet', haiku: 'Haiku' }

/** "claude-sonnet-5-5" and its Bedrock forms read as "Sonnet 5.5"; any other model id is shown as it is. */
export function modelName(id: string): string {
  const match = /claude-(fable|opus|sonnet|haiku)-(\d+)-(\d+)/.exec(id)
  if (!match) return id
  return `${familyNames[match[1] as string]} ${match[2]}.${match[3]}`
}

/** "Sonnet 5.5 · 18,420 units · 12 s": whichever of the model, the units and the seconds are known. */
export function answerDetail(model: string | undefined, units: number, seconds: number | undefined): string {
  const parts: string[] = []
  if (model) parts.push(modelName(model))
  if (units > 0) parts.push(`${units.toLocaleString('en-US')} units`)
  if (seconds !== undefined && seconds > 0) parts.push(`${seconds} s`)
  return parts.join(' · ')
}
