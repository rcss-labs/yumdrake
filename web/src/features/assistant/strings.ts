// Every string the assistant UI shows. Wording follows the mock (docs/superpowers/mockups); later tasks import from here.

export const S = {
  ask: 'Ask Yumdrake',
  shortcutMac: '⌘K',
  shortcutOther: 'Ctrl+K',
  panelTitle: 'Assistant',
  footer: 'Reads with your permissions · read-only',
  send: 'Send',
  stop: 'Stop',
  close: 'Close',
  inputLabel: 'Ask the assistant',
  newConversation: 'New conversation',
  recent: 'Recent conversations',
  deleteConversation: 'Delete',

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
  missingGrant: (action: string) => `You need "${action}" here to do this.`,
  cannotRerun: 'This run can no longer be re-run: it has not ended, or every service updated.',
  cannotCancel: 'This run has already finished or is already being cancelled.',

  // How a tool line of an answer reads.
  toolDenied: 'not allowed',
  toolPolicy: 'hidden by the data policy',
  toolError: 'failed',

  // Limits, in the words of the panel. resetsAt is a time the caller has already formatted.
  budgetDay: (resetsAt: string) => `You have used your allowance for today. It resets at ${resetsAt}.`,
  budgetMonth: (resetsAt: string) => `The monthly budget for the assistant is spent. It resets on ${resetsAt}.`,
  unitsToday: (used: number, cap: number) => `${used.toLocaleString('en-US')} of ${cap.toLocaleString('en-US')} tokens used today`,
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
      { label: 'Why did billing fail?', task: 'explain_failure' },
      { label: 'Who deployed billing this week?', task: 'ask' },
    ],
    approval: [
      { label: 'Is anything risky in this plan?', task: 'plan_summary' },
      { label: 'What changed since the last run?', task: 'ask' },
    ],
    job: [
      { label: 'What does this job do?', task: 'explain_job' },
      { label: 'Why did the sync fail?', task: 'explain_sync' },
    ],
    inventory: [
      { label: 'What differs between staging and prod?', task: 'ask' },
      { label: 'Which services have no owner label?', task: 'ask' },
    ],
    overview: [
      { label: 'Any failed prod runs lately?', task: 'ask' },
      { label: 'What differs between staging and prod?', task: 'ask' },
    ],
    queue: [
      { label: 'Why is the oldest run still queued?', task: 'ask' },
      { label: 'Any failed prod runs lately?', task: 'ask' },
    ],
    other: [
      { label: 'How do I pass a value between steps?', task: 'ask' },
      { label: 'Any failed prod runs lately?', task: 'ask' },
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
    pricesPerMillion: 'Prices per million tokens',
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
    bedrockModelsNote: 'Foundation-model ids of the region only; no inference profiles',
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
    priceInput: 'Input',
    priceOutput: 'Output',
    saved: 'Settings saved',
    problems: {
      modelRequired: 'Give a model id',
      modelFormat: 'A model id has no spaces and is at most 200 characters',
      bedrockModel: 'Bedrock runs in one region: use a model id that starts with anthropic., with no us., eu. or global. prefix and no ARN',
      price: 'A price is from 0 to 10000 dollars per million tokens',
      monthlyRange: 'The monthly cap is from 0 to 1000000 dollars',
      capNeedsPrices: 'Set all four prices before a monthly cap',
      dailyRange: 'Units a day are from 1 to 100000000',
      turnRange: 'Units an answer are from 1000 to 1000000',
      secretRequired: 'Give the secret name',
      secretPrefix: (prefix: string) => `The secret name must start with ${prefix}`,
    },
  },
  riskLevel: { low: 'Low risk', medium: 'Medium risk', high: 'High risk' },
} as const
