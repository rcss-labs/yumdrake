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
import { useMarkCardOpened } from './conversationQueries'
import { AssistantIcon, type AssistantIconName } from './icons'
import { S } from './strings'
import { cx } from '../../ui/classnames'
import '../../ui/Dialog.css'
import './action-card.css'

export interface ActionCardProps {
  card: AssistantCard
  /** The risk of the turn the card came from; the pill is drawn only when the turn had one. */
  risk?: 'low' | 'medium' | 'high'
  onDone?(runId: number): void
}

const kindIcon: Record<AssistantCard['kind'], AssistantIconName> = { run: 'play', rerun_failed: 'rerun', cancel: 'cancel' }

const runPath = (runId: number) => `/api/v1/runs/${runId}`

export function ActionCard({ card, risk, onDone }: ActionCardProps) {
  const me = useMe()
  const queryClient = useQueryClient()
  const action = cardAction(card.kind)
  const environment = cardEnvironment(card)
  const isRun = card.kind === 'run'
  const runId = card.run_id ?? 0

  const runQuery = useApiGet<RunDetail>([...runsKey, 'detail', runId], runPath(runId), { enabled: !isRun && runId > 0 })
  const jobQuery = useApiGet<JobDetail>(['jobs', String(card.job_id)], `/api/v1/jobs/${card.job_id}`, { enabled: isRun && card.job_id !== undefined })
  const inventoryQuery = useApiGet<Inventory>(['inventory'], '/api/v1/inventory', { enabled: isRun })

  const markOpened = useMarkCardOpened(card.id)
  const openedSent = useRef(false)
  // The server keeps the first time the person opens the review; asking once per card is enough.
  const reviewOpened = () => {
    if (openedSent.current) return
    openedSent.current = true
    markOpened.mutate()
  }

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
  const details = cardDetails(card, { run: runQuery.data, jobTitle: jobQuery.data?.title, environmentLabel: target?.label })
  const detailsLoading = isRun ? jobQuery.isPending : runQuery.isPending

  return (
    <section className="action-card" aria-label={title}>
      <header className="action-card-head">
        <span className="action-card-icon" aria-hidden="true">
          <AssistantIcon name={kindIcon[card.kind]} />
        </span>
        <h3 className="action-card-title">{title}</h3>
        {risk && (
          <span className="action-card-risk" data-level={risk}>
            {S.riskLevel[risk]}
          </span>
        )}
      </header>
      {card.reason && <p className="action-card-reason">{card.reason}</p>}
      {detailsLoading ? (
        <div className="action-card-skeleton" role="presentation" aria-hidden="true" />
      ) : (
        details.length > 0 && (
          <div className="action-card-details" role="group" aria-label={S.cardDetails}>
            <dl>
              {details.map(([term, value]) => (
                <div key={term} className="action-card-detail">
                  <dt>{term}</dt>
                  <dd>{value}</dd>
                </div>
              ))}
            </dl>
          </div>
        )
      )}
      {result === null ? (
        <footer className="action-card-foot">
          <span className="action-card-as-you">
            <AssistantIcon name="person" size={14} />
            {S.runsAsYou}
          </span>
          {isRun && allowed ? (
            <Link className="ui-btn ui-btn-primary ui-btn-sm" to={jobPath} onClick={reviewOpened}>
              <span className="ui-btn-label">{S.reviewAndConfirm}</span>
            </Link>
          ) : (
            <Button
              variant="primary"
              size="sm"
              disabled={!allowed}
              onClick={() => {
                reviewOpened()
                setOpened((count) => count + 1)
                confirm.reset()
                setOpen(true)
              }}
            >
              {S.reviewAndConfirm}
            </Button>
          )}
        </footer>
      ) : (
        <footer className={cx('action-card-foot', 'action-card-started')}>
          <span className="action-card-as-you">
            <AssistantIcon name="check" size={14} strokeWidth={2.4} />
            {card.kind === 'cancel' ? S.cancelRequested(result) : S.runStarted(result)}
          </span>
          <Link to={`/runs/${result}`}>{S.viewRun}</Link>
        </footer>
      )}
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

interface CardDetailsSource {
  run: RunDetail | undefined
  jobTitle: string | undefined
  environmentLabel: string | undefined
}

/** The rows of the details grid: what exactly confirming would do. */
function cardDetails(card: AssistantCard, source: CardDetailsSource): [string, string][] {
  if (card.kind === 'run') {
    const environment = cardEnvironment(card)
    return [
      [S.detailJob, source.jobTitle || `#${card.job_id}`],
      [S.detailEnvironment, source.environmentLabel ? `${environment} (${source.environmentLabel})` : environment],
    ]
  }
  if (!source.run) return []
  const services = serviceProgress(source.run).filter((service) => card.kind !== 'rerun_failed' || !service.updated)
  const versions = [...new Set(services.map((service) => service.version).filter((version) => version !== ''))]
  const rows: [string, string][] = [[S.detailRun, `#${source.run.id}`]]
  if (services.length > 0) rows.push([S.detailServices, services.map((service) => service.service).join(', ')])
  if (versions.length > 0) rows.push([S.detailVersion, versions.join(', ')])
  return rows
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
