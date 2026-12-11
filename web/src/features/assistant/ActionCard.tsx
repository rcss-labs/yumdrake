// An action the assistant proposes. The person reviews it and confirms; the card never acts without that,
// and the request carries the card's id so the server can check it was really proposed.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { api } from '../../api/client'
import { useApiGet } from '../../api/hooks'
import type { ApiError } from '../../api/error'
import type { AssistantCard, Inventory, JobDetail, RunDetail } from '../../api/types'
import { can } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Button, Note } from '../../ui'
import { ACTION_WORDS } from '../admin/grantWords'
import { approvalsKey, runsKey } from '../runs/queries'
import { serviceProgress } from '../runs/runModel'
import { CARD_HEADER, cancelApplies, cardAction, cardEnvironment, cardTitle, rerunApplies } from './cardModel'
import { S } from './strings'
import '../../ui/Dialog.css'
import './action-card.css'

export interface ActionCardProps {
  card: AssistantCard
  onDone?(runId: number): void
}

const runPath = (runId: number) => `/api/v1/runs/${runId}`

export function ActionCard({ card, onDone }: ActionCardProps) {
  const me = useMe()
  const queryClient = useQueryClient()
  const action = cardAction(card.kind)
  const environment = cardEnvironment(card)
  const isRun = card.kind === 'run'
  const runId = card.run_id ?? 0

  const runQuery = useApiGet<RunDetail>([...runsKey, 'detail', runId], runPath(runId), { enabled: !isRun && runId > 0 })
  const jobQuery = useApiGet<JobDetail>(['jobs', String(card.job_id)], `/api/v1/jobs/${card.job_id}`, { enabled: isRun && card.job_id !== undefined })
  const inventoryQuery = useApiGet<Inventory>(['inventory'], '/api/v1/inventory', { enabled: isRun })

  const [opened, setOpened] = useState(0)
  const [open, setOpen] = useState(false)
  // The dialog reads the run again on every opening: a key of its own, no cache.
  const fresh = useQuery<RunDetail, ApiError>({
    queryKey: [...runsKey, 'assistant-card', runId, opened],
    queryFn: () => api<RunDetail>('GET', runPath(runId)),
    enabled: open && !isRun,
    gcTime: 0,
    staleTime: 0,
  })

  const [result, setResult] = useState<number | null>(null)
  const confirm = useMutation<RunDetail, ApiError>({
    mutationFn: () =>
      card.kind === 'rerun_failed'
        ? api<RunDetail>('POST', `${runPath(runId)}/rerun-failed`, { start: true }, { headers: { [CARD_HEADER]: card.id } })
        : api<RunDetail>('POST', `${runPath(runId)}/cancel`, undefined, { headers: { [CARD_HEADER]: card.id } }),
    onSuccess: async (run) => {
      await Promise.all([queryClient.invalidateQueries({ queryKey: runsKey }), queryClient.invalidateQueries({ queryKey: approvalsKey })])
      setOpen(false)
      setResult(run.id)
      onDone?.(run.id)
    },
  })

  // Who may do it, and where: the run's own target, or for a run card the environment's label and the job's folder.
  const target = isRun
    ? {
        label: inventoryQuery.data?.environments.find((candidate) => candidate.name === environment)?.label,
        environment,
        folderId: jobQuery.data?.folder_id,
      }
    : runQuery.data && { label: runQuery.data.label, environment: runQuery.data.environment, folderId: runQuery.data.folder_id }
  const allowed = target !== undefined && (isRun ? inventoryQuery.isSuccess && jobQuery.isSuccess : true) && can(me, action, target)
  const known = target !== undefined && (!isRun || (inventoryQuery.isSuccess && jobQuery.isSuccess))
  const missingGrant = known && !allowed

  const title = cardTitle(card, jobQuery.data?.title)
  const jobPath = `/jobs/${card.job_id}?tab=run&env=${encodeURIComponent(environment)}&assistant_card=${encodeURIComponent(card.id)}`

  return (
    <section className="action-card" aria-label={title}>
      <h3 className="action-card-title">{title}</h3>
      {card.reason && <p className="action-card-reason">{card.reason}</p>}
      <div className="action-card-actions">
        {isRun && allowed ? (
          <Link className="ui-btn ui-btn-primary" to={jobPath}>
            <span className="ui-btn-label">{S.reviewAndConfirm}</span>
          </Link>
        ) : (
          <Button
            variant="primary"
            disabled={!allowed || result !== null}
            onClick={() => {
              setOpened((count) => count + 1)
              confirm.reset()
              setOpen(true)
            }}
          >
            {S.reviewAndConfirm}
          </Button>
        )}
        {result !== null && <Link to={`/runs/${result}`}>{`Run #${result}`}</Link>}
      </div>
      {missingGrant && <Note>{S.missingGrant(ACTION_WORDS[action])}</Note>}
      {open && card.kind !== 'run' && (
        <CardDialog
          card={card}
          run={fresh.data}
          loading={fresh.isPending}
          error={fresh.error?.message ?? confirm.error?.message}
          busy={confirm.isPending}
          onConfirm={() => confirm.mutate()}
          onClose={() => setOpen(false)}
        />
      )}
    </section>
  )
}

interface CardDialogProps {
  card: AssistantCard
  run: RunDetail | undefined
  loading: boolean
  error: string | undefined
  busy: boolean
  onConfirm(): void
  onClose(): void
}

// A native dialog like ConfirmDialog, but its confirm button may be disabled while the run is read or no longer fits.
function CardDialog({ card, run, loading, error, busy, onConfirm, onClose }: CardDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const dialog = dialogRef.current
    if (!dialog) return undefined
    dialog.showModal()
    return () => dialog.close()
  }, [])

  const rerun = card.kind === 'rerun_failed'
  const applies = run ? (rerun ? rerunApplies(run.state) && run.kind !== 'restore' && serviceProgress(run).some((service) => !service.updated) : cancelApplies(run.state)) : false
  const services = run ? serviceProgress(run).filter((service) => !rerun || !service.updated).map((service) => service.service) : []

  return (
    <dialog
      ref={dialogRef}
      className="ui-dialog"
      aria-label={cardTitle(card)}
      onCancel={(event) => {
        event.preventDefault()
        onClose()
      }}
    >
      <h2 className="ui-dialog-title">{cardTitle(card)}</h2>
      <div className="ui-dialog-body">
        {run && (
          <p>{`Run #${run.id} is ${run.state.replace(/_/g, ' ')} in ${run.environment}${services.length > 0 ? `. Services: ${services.join(', ')}` : ''}. ${S.runsAsYou}.`}</p>
        )}
        {run && !applies && <Note>{rerun ? S.cannotRerun : S.cannotCancel}</Note>}
        {error && <Note tone="error">{error}</Note>}
      </div>
      <div className="ui-dialog-actions">
        <Button onClick={onClose}>Go back</Button>
        <Button variant={rerun ? 'primary' : 'danger'} loading={busy} disabled={loading || !applies || busy} onClick={onConfirm}>
          {rerun ? 'Re-run failed' : 'Cancel run'}
        </Button>
      </div>
    </dialog>
  )
}
