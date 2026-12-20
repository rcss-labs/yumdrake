// Every string the assistant UI shows. Wording follows the mock (docs/superpowers/mockups); later tasks import from here.

export const S = {
  ask: 'Ask Yumdrake',
  panelTitle: 'Assistant',
  footer: 'Reads with your permissions · read-only',
  send: 'Send',
  stop: 'Stop',
  close: 'Close',
  inputLabel: 'Ask the assistant',
  newConversation: 'New conversation',
  recent: 'Recent',
  deleteConversation: 'Delete',
  historyLabel: 'Recent conversations',
  historyTitle: 'Recent conversations',
  historyNote: 'Old conversations are deleted automatically, and only you can see yours.',
  historyEmpty: 'No conversations yet. Ask something and it will be kept here.',
  loadingHistory: 'Loading conversations',
  contextLooking: 'Looking at',
  startNote: 'I read with your permissions and never change anything unless you confirm it.',
  startTitle: {
    run: 'What do you want to know about this run?',
    approval: 'What do you want to know about this plan?',
    job: 'What do you want to know about this job?',
    inventory: 'What do you want to know about the inventory?',
    overview: 'What do you want to know about your deployments?',
    queue: 'What do you want to know about the queue?',
    other: 'What do you want to know about Yumdrake?',
  },

  // The end of an answer.
  helpful: 'Helpful',
  notHelpful: 'Not helpful',
  copy: 'Copy',
  copied: 'Copied',
  composerPlaceholder: 'Ask about this page, a job, or Yumdrake',
  followUpPlaceholder: 'Ask a follow-up',
  backAt: (clock: string) => `Back at ${clock}`,

  // Buttons on the pages the assistant explains.
  explainFailure: 'Explain failure',
  planSummary: 'Plan summary',
  summarisePlan: 'Summarise this plan',
  planSummaryNote: 'Written by the assistant from the plan and run history. It does not approve.',
  askAboutPlan: 'Ask about this plan',
  explainJob: 'Explain this job',
  explainSync: 'Explain sync error',

  // Cards: actions the assistant proposes and the person confirms.
  reviewAndConfirm: 'Review and confirm',
  runsAsYou: 'Runs as you',
  cardDetails: 'Action details',
  detailRun: 'Run',
  detailServices: 'Services',
  detailVersion: 'Version',
  detailJob: 'Job',
  detailEnvironment: 'Environment',
  viewRun: 'View run',
  runStarted: (id: number) => `Run #${id} started`,
  cancelRequested: (id: number) => `Cancel requested for run #${id}`,
  missingGrant: (action: string) => `You need "${action}" here to do this.`,
  cannotRerun: 'This run can no longer be re-run: it has not ended, or every service updated.',
  cannotCancel: 'This run has already finished or is already being cancelled.',

  // How a tool line of an answer reads.
  toolDenied: 'not allowed',
  toolPolicy: 'hidden by the data policy',
  traceThinking: 'Thinking…',
  toolError: 'failed',

  // Limits, in the words of the panel. resetsAt is a time the caller has already formatted.
  limitDayTitle: "You have used today's allowance",
  limitDay: (clock: string, left: string) => `It resets at ${clock}, in ${left}. Your conversations are saved and you can keep reading them.`,
  limitMonthTitle: 'The monthly budget for the assistant is spent',
  limitMonth: (date: string) => `It resets on ${date}. Your conversations are saved and you can keep reading them.`,
  limitDayNoTime: "Your conversations are saved and you can keep reading them. It resets tomorrow.",
  limitMonthNoDate: 'Your conversations are saved and you can keep reading them. It resets next month.',
  backOn: (date: string) => `Back on ${date}`,
  unitsMeter: 'Units used today',
  unitsToday: (used: number, cap: number) => `${used.toLocaleString('en-US')} / ${cap.toLocaleString('en-US')} today`,
  usedThisMonth: (usd: number) => `$${usd.toFixed(2)} used this month`,
  streamLost: 'The answer was cut off. Ask again.',
  tooManyTurns: 'You already have two answers in progress.',
  refusal: 'The model declined to answer this.',
  lineGone: 'That line is no longer available.',
  notInInventory: 'not in the inventory',
  policyWontRead: (label: string) => `The assistant will not read ${label} data.`,

  // The fixed opening message of each task that has one (the task "ask" has none: the person types it).
  openingMessage: {
    explain_failure: 'Explain why this run failed.',
    plan_summary: 'Summarise this plan.',
    explain_job: 'Explain this job.',
    explain_sync: 'Explain this sync error.',
  },

  // Suggestions shown in the panel, by the page it was opened from.
  suggestions: {
    run: [
      { label: 'Why did this run fail?', note: 'Reads the logs and finds the cause', task: 'explain_failure' },
      { label: 'Who deployed here this week?', note: 'Looks at recent runs in this environment', task: 'ask' },
    ],
    approval: [
      { label: 'Is anything risky in this plan?', note: 'Summarises the plan and its risk', task: 'plan_summary' },
      { label: 'What changed since the last run?', note: 'Compares versions and job settings', task: 'ask' },
    ],
    job: [
      { label: 'What does this job do?', note: 'Explains its steps and where it runs', task: 'explain_job' },
      { label: 'Why did the sync fail?', note: 'Reads the sync error and what caused it', task: 'explain_sync' },
    ],
    inventory: [
      { label: 'What differs between staging and prod?', note: 'Compares versions across environments', task: 'ask' },
      { label: 'Which services have no owner label?', note: 'Checks the inventory for missing labels', task: 'ask' },
    ],
    overview: [
      { label: 'Any failed prod runs lately?', note: 'Looks at recent runs that failed in prod', task: 'ask' },
      { label: 'What differs between staging and prod?', note: 'Compares versions across environments', task: 'ask' },
    ],
    queue: [
      { label: 'Why is the oldest run still queued?', note: 'Checks what the run is waiting for', task: 'ask' },
      { label: 'Any failed prod runs lately?', note: 'Looks at recent runs that failed in prod', task: 'ask' },
    ],
    other: [
      { label: 'How do I pass a value between steps?', note: 'Finds the answer in the guides', task: 'ask' },
      { label: 'Any failed prod runs lately?', note: 'Looks at recent runs that failed in prod', task: 'ask' },
    ],
  },

  // The administrator's page.
  admin: {
    title: 'Assistant',
    enabled: 'Enabled',
    provider: 'Provider',
    modelsPerTask: 'Models per task',
    summariesAndChat: 'Summaries and chat',
    rootCauseAndJobs: 'Root cause and jobs',
    pricesPerMillion: 'What the models cost',
    priceLine: (price: { in: number; out: number }) => `$${price.in} in / $${price.out} out per million tokens`,
    priceSource: (source: string, rate: string) => {
      const name =
        source === 'aws_price_list'
          ? 'the AWS price list'
          : source === 'openrouter'
            ? 'the OpenRouter price list'
            : source === 'manual'
              ? 'a price typed in an older version'
              : ''
      const kind = rate === 'global' ? 'global rate' : rate === 'regional' ? 'regional rate' : ''
      return [name, kind].filter((part) => part !== '').join(', ')
    },
    priceChecked: (when: string) => `looked up ${when}`,
    priceStale: 'This price is more than 48 hours old; the last known price is used until a new one arrives',
    priceMissing: 'No price is known yet, so answers are counted without a cost until one arrives',
    priceFree: 'Nothing to pay for this provider',
    pricesNote: 'Prices are looked up automatically from public price lists; there is nothing to type.',
    accessCeiling: 'Access ceiling',
    readAndExplain: 'Read and explain',
    suggestActions: 'Suggest actions',
    dataPolicyByLabel: 'Data policy by label',
    anyOtherLabel: 'Any other label',
    bedrockOnly: 'Bedrock only',
    anyProvider: 'Any provider',
    nothing: 'Nothing',
    redact: 'Redact',
    budget: 'Budget',
    monthlyCap: 'Monthly cap',
    perPersonPerDay: 'Per person per day',
    perAnswer: 'Per answer',
    test: 'Test',
    save: 'Save',
    setInEnvironment: 'Set in the environment',
    bedrockModelsNote: 'Foundation-model ids of the region, or their global inference profile (served from any region)',
    regionLabel: 'AWS region',
    secretNameLabel: 'Secret name',
    providerBedrock: 'Amazon Bedrock',
    providerAnthropic: 'Anthropic API',
    providerOpenAI: 'OpenAI',
    providerGemini: 'Google Gemini',
    providerFake: 'Test provider',
    usedThisMonth: 'Used this month',
    unitsADay: 'units a day',
    unitsAnAnswer: 'units an answer',
    testOk: 'The provider answered',
    testFailed: 'The provider did not answer',
    saved: 'Settings saved',
    problems: {
      modelRequired: 'Give a model id',
      modelFormat: 'A model id has no spaces and is at most 200 characters',
      bedrockModel: 'On Bedrock use a model id that starts with anthropic. or global.anthropic., with no other prefix and no ARN',
      monthlyRange: 'The monthly cap is from 0 to 1000 dollars',
      dailyRange: 'Units a day are from 1000 to 1000000',
      turnRange: 'Units an answer are from 1000 to 200000',
      secretRequired: 'Give the secret name',
      secretPrefix: (prefix: string) => `The secret name must start with ${prefix}`,
    },
  },
  riskLevel: { low: 'Low risk', medium: 'Medium risk', high: 'High risk' },
} as const
