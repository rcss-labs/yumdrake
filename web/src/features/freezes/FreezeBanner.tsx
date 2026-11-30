import { Link } from 'react-router-dom'
import { Note, exactTime } from '../../ui'
import { useFreezes } from '../runs/queries'

/**
 * One warning per active freeze that covers this environment, and this job when the screen knows it
 * (a freeze with no jobs covers every job); nothing when none does.
 */
export function FreezeBanner({ environment, job }: { environment: string; job?: string }) {
  const freezes = useFreezes()
  const matching = (freezes.data?.active ?? []).filter(
    (freeze) => freeze.environment === environment && (job === undefined || freeze.jobs.length === 0 || freeze.jobs.includes(job)),
  )
  return (
    <>
      {matching.map((freeze) => (
        <Note key={freeze.id} tone="warning">
          {`Deployments ${freeze.jobs.length > 0 ? `of ${freeze.jobs.join(', ')} ` : ''}to ${freeze.environment} are frozen until ${exactTime(freeze.expires_at)}: ${freeze.reason}`}{' '}
          <Link to="/freezes">See all freezes</Link>
        </Note>
      ))}
    </>
  )
}
