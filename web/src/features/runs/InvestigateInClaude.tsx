// "Investigate in Claude Code": hands a run to the person's own Claude Code, with the CLI or as a pasted prompt.
import { useEffect, useId, useRef, useState } from 'react'
import { api, errorMessage } from '../../api/client'
import type { RunDetail } from '../../api/types'
import { Button, Note } from '../../ui'

/** The run states the button is offered in: the failed ones, and the ones that may be stuck. */
const investigable = ['failed', 'partially_succeeded', 'queued', 'waiting_approval', 'running', 'needs_reconciliation']

export const INSTALL_CLI_URL = 'https://github.com/rcss-labs/yumdrake/blob/main/cli/README.md#install'

/** How long "Copied" stays before the button says what it does again. */
const COPIED_MS = 2000

interface HandoffResponse {
  prompt: string
  truncated: boolean
}

type CopyState = { kind: 'idle' } | { kind: 'busy' } | { kind: 'copied'; truncated: boolean } | { kind: 'failed'; message: string }

export function mayInvestigate(run: RunDetail): boolean {
  return investigable.includes(run.state)
}

export function InvestigateInClaude({ run }: { run: RunDetail }) {
  const [open, setOpen] = useState(false)
  const root = useRef<HTMLDivElement>(null)
  const panelId = useId()

  useEffect(() => {
    if (!open) return
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setOpen(false)
    }
    const onPointer = (event: MouseEvent) => {
      if (root.current && event.target instanceof Node && !root.current.contains(event.target)) setOpen(false)
    }
    document.addEventListener('keydown', onKey)
    document.addEventListener('mousedown', onPointer)
    return () => {
      document.removeEventListener('keydown', onKey)
      document.removeEventListener('mousedown', onPointer)
    }
  }, [open])

  return (
    <div className="run-investigate" ref={root}>
      <Button aria-haspopup="dialog" aria-expanded={open} aria-controls={open ? panelId : undefined} onClick={() => setOpen((was) => !was)}>
        Investigate in Claude Code
      </Button>
      {open && <InvestigatePanel id={panelId} runId={run.id} />}
    </div>
  )
}

function useCopier() {
  const [state, setState] = useState<CopyState>({ kind: 'idle' })
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const settle = (next: CopyState) => {
    setState(next)
    clearTimeout(timer.current)
    if (next.kind === 'copied') timer.current = setTimeout(() => setState({ kind: 'idle' }), COPIED_MS)
  }
  return { state, settle, busy: () => setState({ kind: 'busy' }) }
}

function InvestigatePanel({ id, runId }: { id: string; runId: number }) {
  const command = `yumdrake investigate run ${runId}`
  const commandCopy = useCopier()
  const promptCopy = useCopier()

  const copyCommand = async () => {
    try {
      await navigator.clipboard.writeText(command)
      commandCopy.settle({ kind: 'copied', truncated: false })
    } catch {
      commandCopy.settle({ kind: 'failed', message: "Couldn't copy. Select the command and copy it." })
    }
  }

  const copyPrompt = async () => {
    promptCopy.busy()
    let handoff: HandoffResponse
    try {
      handoff = await api<HandoffResponse>('GET', `/api/v1/runs/${runId}/handoff`)
    } catch (caught) {
      promptCopy.settle({ kind: 'failed', message: errorMessage(caught) })
      return
    }
    try {
      await navigator.clipboard.writeText(handoff.prompt)
      promptCopy.settle({ kind: 'copied', truncated: handoff.truncated })
    } catch {
      promptCopy.settle({ kind: 'failed', message: "Couldn't copy to the clipboard." })
    }
  }

  return (
    <div className="run-investigate-panel" role="dialog" aria-label="Investigate in Claude Code" id={id}>
      <section>
        <h3>I have the Yumdrake CLI</h3>
        <p>Run this in your repository. It gathers the evidence into a folder and starts Claude Code with a prompt ready.</p>
        <div className="run-investigate-command">
          <code>{command}</code>
          <Button size="sm" onClick={() => void copyCommand()}>
            {commandCopy.state.kind === 'copied' ? 'Copied' : 'Copy command'}
          </Button>
        </div>
        {commandCopy.state.kind === 'failed' && <Note tone="error">{commandCopy.state.message}</Note>}
        <p className="run-investigate-hint">
          No CLI yet?{' '}
          <a href={INSTALL_CLI_URL} target="_blank" rel="noreferrer">
            Install the Yumdrake CLI
          </a>
          .
        </p>
      </section>
      <section>
        <h3>I don&apos;t have the CLI</h3>
        <p>Copy one prompt with everything inline (the run, its errors, the log tail, the plan and the job) and paste it into Claude Code.</p>
        <Button loading={promptCopy.state.kind === 'busy'} onClick={() => void copyPrompt()}>
          {promptCopy.state.kind === 'copied' ? 'Copied' : 'Copy full prompt'}
        </Button>
        {promptCopy.state.kind === 'copied' && promptCopy.state.truncated && (
          <p className="run-investigate-hint">Part of the log and definitions was cut to fit the prompt; the rest is complete.</p>
        )}
        {promptCopy.state.kind === 'failed' && <Note tone="error">{promptCopy.state.message}</Note>}
      </section>
    </div>
  )
}
