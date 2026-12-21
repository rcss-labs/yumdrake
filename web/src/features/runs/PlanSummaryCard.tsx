import { useAssistant, useFeatureOn } from '../assistant/context'
import { AnswerText } from '../assistant/AnswerText'
import { ErrorNote, RiskNote } from '../assistant/MessageParts'
import { S } from '../assistant/strings'
import { can } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Button, Loading, Note } from '../../ui'
import { usePlanSummary } from './usePlanSummary'
import './plan-panel.css'

export interface PlanSummaryCardProps {
  runId: number
  /** The run's label and environment: the grant the person needs to see the card. Without a label nothing is drawn. */
  label?: string
  environment?: string
  page: 'run' | 'approval'
}

/** The assistant's summary of a plan, beside the approval it does not replace. Drawn only for a person who may use the assistant on this run. */
export function PlanSummaryCard(props: PlanSummaryCardProps) {
  const { visible, open, setFocus } = useAssistant()
  const me = useMe()
  const featureOn = useFeatureOn()
  if (!visible || !featureOn('plan_summary') || props.label === undefined || !can(me, 'use_assistant', { label: props.label, environment: props.environment })) {
    return null
  }
  return <SummaryBody {...props} label={props.label} open={open} setFocus={setFocus} />
}

function SummaryBody({
  runId,
  environment,
  page,
  open,
  setFocus,
}: PlanSummaryCardProps & Pick<ReturnType<typeof useAssistant>, 'open' | 'setFocus'> & { label: string }) {
  const summary = usePlanSummary(runId)
  return (
    <section className="plan-summary" aria-label={S.planSummary}>
      <h3 className="plan-summary-title">{S.planSummary}</h3>
      {summary.state === 'idle' && (
        <Button onClick={summary.start}>{S.summarisePlan}</Button>
      )}
      {summary.state === 'loading' && <Loading />}
      {summary.state === 'error' && <ErrorNote code="error" message={summary.error ?? ''} />}
      {(summary.state === 'loading' || summary.state === 'done') && (
        <>
          {summary.risk && <RiskNote level={summary.risk.level} note={summary.risk.note} />}
          <AnswerText text={summary.text} citations={summary.citations} onCite={setFocus} />
          <Note>{S.planSummaryNote}</Note>
          {summary.state === 'done' && (
            <Button onClick={() => open({ task: 'ask', context: { page, run_id: runId, environment } })}>
              {S.askAboutPlan}
            </Button>
          )}
        </>
      )}
    </section>
  )
}
