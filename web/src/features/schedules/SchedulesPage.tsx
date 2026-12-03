import { useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import type { Schedule } from '../../api/types'
import { canSomewhere } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Button, Card, ConfirmDialog, DataTable, EmptyState, ErrorState, Field, Loading, Note, PageHeader, Select, type DataColumn } from '../../ui'
import { FiringText, NextText } from './scheduleText'
import { useDeleteSchedule, usePauseSchedule, useResumeSchedule, useSchedules } from './queries'
import './schedules.css'

const filterNames = ['job', 'environment', 'owner', 'state'] as const

export function SchedulesPage() {
  const me = useMe()
  const [params, setParams] = useSearchParams()
  const filter = Object.fromEntries(filterNames.map((name) => [name, params.get(name) ?? '']))
  const everything = useSchedules()
  const shown = useSchedules(filter)
  const pause = usePauseSchedule()
  const resume = useResumeSchedule()
  const remove = useDeleteSchedule()
  const [deleting, setDeleting] = useState<Schedule | null>(null)
  const [failure, setFailure] = useState('')

  const act = async (run: () => Promise<unknown>) => {
    setFailure('')
    try {
      await run()
    } catch (error) {
      setFailure(errorMessage(error))
    }
  }

  const all = everything.data?.schedules ?? []
  const jobs = [...new Map(all.map((schedule) => [schedule.job_id, schedule.job_title || schedule.job_id])).entries()]
  const environments = [...new Set(all.map((schedule) => schedule.environment))].sort()
  const owners = [...new Map(all.map((schedule) => [schedule.owner_id, schedule.owner_name])).entries()]
  const choose = (name: string, value: string) => {
    const next = new URLSearchParams(params)
    if (value === '') next.delete(name)
    else next.set(name, value)
    setParams(next)
  }

  const columns: DataColumn<Schedule>[] = [
    { key: 'name', header: 'Name', render: (schedule) => <Link to={`/schedules/${schedule.id}`}>{schedule.name}</Link> },
    { key: 'job', header: 'Job', render: (schedule) => schedule.job_title || schedule.job_id },
    { key: 'environment', header: 'Environment', render: (schedule) => <span className="mono">{schedule.environment}</span> },
    { key: 'when', header: 'When', render: (schedule) => schedule.when },
    { key: 'next', header: 'Next', render: (schedule) => <NextText schedule={schedule} /> },
    { key: 'last', header: 'Last', render: (schedule) => (schedule.last_firing ? <FiringText firing={schedule.last_firing} /> : '-') },
    { key: 'owner', header: 'Owner', render: (schedule) => schedule.owner_name },
    {
      key: 'actions',
      header: <span className="schedules-visually-hidden">Actions</span>,
      render: (schedule) =>
        schedule.can_manage ? (
          <span className="schedules-actions">
            {schedule.state === 'paused' ? (
              <Button size="sm" aria-label={`Resume ${schedule.name}`} onClick={() => void act(() => resume.mutateAsync(schedule))}>
                Resume
              </Button>
            ) : schedule.state === 'active' ? (
              <Button size="sm" aria-label={`Pause ${schedule.name}`} onClick={() => void act(() => pause.mutateAsync(schedule))}>
                Pause
              </Button>
            ) : null}
            <Link className="ui-btn ui-btn-sm" to={`/schedules/${schedule.id}/edit`} aria-label={`Edit ${schedule.name}`}>
              Edit
            </Link>
            <Button size="sm" variant="danger" aria-label={`Delete ${schedule.name}`} onClick={() => setDeleting(schedule)}>
              Delete
            </Button>
          </span>
        ) : null,
    },
  ]

  return (
    <>
      <PageHeader
        title="Schedules"
        lead="A schedule starts a run later, once or every week, with the authority of the person who saved it."
        actions={
          canSomewhere(me, 'manage_schedules') ? (
            <Link className="ui-btn ui-btn-primary" to="/schedules/new">
              New schedule
            </Link>
          ) : undefined
        }
      />
      <div className="schedules-filters">
        <Field label="Job">
          <Select value={filter.job} onChange={(event) => choose('job', event.target.value)}>
            <option value="">All jobs</option>
            {jobs.map(([id, title]) => (
              <option key={id} value={id}>
                {title}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Environment">
          <Select value={filter.environment} onChange={(event) => choose('environment', event.target.value)}>
            <option value="">All environments</option>
            {environments.map((name) => (
              <option key={name} value={name}>
                {name}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Owner">
          <Select value={filter.owner} onChange={(event) => choose('owner', event.target.value)}>
            <option value="">Everyone</option>
            {owners.map(([id, name]) => (
              <option key={id} value={String(id)}>
                {name}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="State">
          <Select value={filter.state} onChange={(event) => choose('state', event.target.value)}>
            <option value="">Any state</option>
            <option value="active">Active</option>
            <option value="paused">Paused</option>
            <option value="done">Done</option>
          </Select>
        </Field>
      </div>
      {failure && <Note tone="error">{failure}</Note>}
      {shown.isPending && <Loading />}
      {shown.isError && <ErrorState error={shown.error} onRetry={() => void shown.refetch()} />}
      {shown.data && (
        <Card flush>
          <DataTable
            label="Schedules"
            columns={columns}
            rows={shown.data.schedules}
            rowKey={(schedule) => schedule.id}
            minWidth={880}
            empty={
              <EmptyState title="No schedules">
                {all.length === 0 ? 'Nothing is scheduled yet.' : 'No schedule matches these filters.'}
              </EmptyState>
            }
          />
        </Card>
      )}
      <ConfirmDialog
        open={deleting !== null}
        title={`Delete ${deleting?.name ?? 'the schedule'}?`}
        body="It will not run again. Runs it already started are kept."
        confirmLabel="Delete schedule"
        danger
        onConfirm={() => {
          const schedule = deleting
          setDeleting(null)
          if (schedule) void act(() => remove.mutateAsync(schedule))
        }}
        onCancel={() => setDeleting(null)}
      />
    </>
  )
}
