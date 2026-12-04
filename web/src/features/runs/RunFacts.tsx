// The facts row of the run page: where, who, when, how long, which versions, and the strip of services.
import { Link } from 'react-router-dom'
import type { RunDetail } from '../../api/types'
import { Facts, ServiceStrip, Tag, Time, formatDuration, type Fact } from '../../ui'
import { plural, serviceProgress, updatedCount } from './runModel'

function runningMilliseconds(run: RunDetail): number | undefined {
  if (!run.started_at) return undefined
  const end = run.finished_at ? Date.parse(run.finished_at) : Date.now()
  return Math.max(0, end - Date.parse(run.started_at))
}

export function RunFacts({ run }: { run: RunDetail }) {
  const services = serviceProgress(run)
  const versions = Array.from(new Set(services.map((service) => service.version).filter(Boolean)))
  const duration = runningMilliseconds(run)
  const items: Fact[] = [
    {
      label: 'Environment',
      value: (
        <>
          <span className="mono">{run.environment}</span> <Tag>{run.label}</Tag>
        </>
      ),
    },
    {
      label: 'Started by',
      value: (
        <>
          <div>{run.requested_by_name}</div>
          {run.via === 'run-job' && run.started_by_run ? (
            <div className="run-fact-sub">
              Started by run <Link to={`/runs/${run.started_by_run}`}>{`#${run.started_by_run}`}</Link>
            </div>
          ) : run.via === 'schedule' && run.schedule_id ? (
            <div className="run-fact-sub">
              Started by schedule <Link to={`/schedules/${run.schedule_id}`}>{run.schedule_name}</Link>, owned by {run.requested_by_name}
            </div>
          ) : run.via === 'trigger' && run.trigger_name ? (
            <div className="run-fact-sub">
              Started by trigger {run.trigger_name}, owned by {run.requested_by_name}
            </div>
          ) : (
            run.via && <div className="run-fact-sub">{`via ${run.via}`}</div>
          )}
        </>
      ),
    },
    { label: 'Started', value: <Time iso={run.started_at} fallback="Not started yet" /> },
    { label: 'Duration', value: duration === undefined ? 'Not started yet' : formatDuration(duration) },
    { label: 'Versions', value: versions.length > 0 ? <span className="mono">{versions.join(', ')}</span> : 'Not available' },
  ]
  for (const input of run.inputs ?? []) {
    items.push({ label: input.title, value: <span className="mono">{input.value === '' ? 'empty' : input.value}</span> })
  }
  const started = run.started_runs ?? []
  if (started.length > 0) {
    items.push({
      label: 'Runs started',
      value: (
        <>
          {started.map((child) => (
            <div key={`${child.step}-${child.run ?? 'hidden'}`}>
              {child.visible && child.run != null ? (
                <>
                  {`${child.step}: `}
                  <Link to={`/runs/${child.run}`}>{`#${child.run}`}</Link>
                  {` ${child.job_name || child.job_id} (${child.state})`}
                </>
              ) : (
                `${child.step}: a run was started; you may not look into its job`
              )}
            </div>
          ))}
        </>
      ),
    })
  }
  if (services.length > 0) {
    const updated = updatedCount(run)
    items.push({
      label: `${plural(services.length, 'service')}, ${updated} updated`,
      value: (
        <ServiceStrip
          size="lg"
          label={`${plural(services.length, 'service')}, ${updated} updated`}
          cells={services.map((service) => ({ status: service.status, title: `${service.service} ${service.version}` }))}
        />
      ),
    })
  }
  return <Facts items={items} />
}
