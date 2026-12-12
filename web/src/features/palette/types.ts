import type { AssistantStatus, EnvironmentSummary, JobSummary, Me, PaletteMatch, ServiceSummary } from '../../api/types'

/** What an entry of the command palette is; shown as a small tag next to its title. */
export type PaletteKind = 'page' | 'job' | 'service' | 'environment' | 'run' | 'action'

/**
 * What choosing an entry does. Every action opens an existing screen or panel; none acts by itself, so the
 * server's own checks still decide on submit.
 */
export type PaletteTarget =
  | { kind: 'navigate'; to: string }
  | { kind: 'ask' }
  /** Ask the server to read the words as a job to start; only ever navigates to the run form afterwards. */
  | { kind: 'fill'; text: string }
  /** One reading the person picked from the server's answer: opens the run form filled in from it. */
  | { kind: 'match'; match: PaletteMatch; text: string }

export interface PaletteItem {
  /** Stable across visits (it is what the recent list stores): "page:/jobs", "job:deploy-api", "run:42", "action:freeze:prod". */
  id: string
  kind: PaletteKind
  title: string
  /** One short line under the title: a folder, environments, a label. */
  subtitle?: string
  /** Further words the search matches, such as a job's id. */
  keywords?: string[]
  target: PaletteTarget
}

/** Everything buildItems needs; all of it is data the app already loads. */
export interface PaletteSources {
  me: Me
  jobs: JobSummary[]
  environments: EnvironmentSummary[]
  /** Empty for a person without view_inventory: the server sends no services then. */
  services: ServiceSummary[]
  /** Whether the assistant is drawn for this person (AssistantApi.visible). */
  assistantVisible: boolean
  assistantStatus: AssistantStatus | undefined
}

/** How many entries the recent list keeps. */
export const MAX_RECENT = 8

/** How many results the palette shows at most. */
export const MAX_RESULTS = 50

/** Fixed wording, shared by the component, its tests and the browser test. */
export const P = {
  dialogLabel: 'Command palette',
  inputLabel: 'Search pages, jobs, services, runs and actions',
  listLabel: 'Results',
  openButton: 'Search',
  noMatches: (query: string) => `Nothing matches "${query}".`,
  recentTag: 'Recent',
  askTitle: 'Ask Yumdrake',
  fillTitle: (text: string) => `Fill the run form: "${text}"`,
  fillOff: (reason: string) => `Fill the run form from plain words is off: ${reason}.`,
  asking: 'Reading your words…',
  chooseHeading: 'Which one did you mean?',
  kindTag: {
    page: 'Page',
    job: 'Job',
    service: 'Service',
    environment: 'Environment',
    run: 'Run',
    action: 'Action',
  } satisfies Record<PaletteKind, string>,
} as const
