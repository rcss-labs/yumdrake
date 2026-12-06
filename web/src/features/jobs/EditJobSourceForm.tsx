import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { JobDetail } from '../../api/types'
import { Button, Card, Field, Note, ProblemList, TextInput } from '../../ui'
import { fieldOf, type FieldName } from './AddJobForm'
import { useChangeJobSource } from './jobQueries'
import './jobs.css'

interface EditJobSourceFormProps {
  job: JobDetail
  /** The id in the page address, which the request names the job by. */
  routeId: string
  onDone: () => void
}

/** Points a registered job at another file: a file that moved, another branch or another repository. */
export function EditJobSourceForm({ job, routeId, onDone }: EditJobSourceFormProps) {
  const [repo, setRepo] = useState(job.repo)
  const [branch, setBranch] = useState(job.branch)
  const [path, setPath] = useState(job.path)
  const change = useChangeJobSource(routeId)

  const submit = (event: FormEvent) => {
    event.preventDefault()
    change.mutate({ repo: repo.trim(), branch: branch.trim(), path: path.trim() }, { onSuccess: onDone })
  }

  const error = change.error
  const onField = error ? fieldOf(error) : undefined
  const message = error ? errorMessage(error) : undefined
  const fieldError = (name: FieldName) => (onField === name ? message : undefined)

  return (
    <Card>
      <form className="jobs-form" onSubmit={submit} noValidate>
        <div>
          <h2>Edit source</h2>
          <p className="jobs-sub">
            Where Yumdrake reads this job from. It reads and checks the file at the new place before anything changes. The job keeps
            its runs, schedules and triggers; if the file there names another job id, the job takes that id and its address changes.
          </p>
        </div>
        <div className="jobs-form-grid">
          <Field label="Repository" hint="Owner and name, for example example-org/search" error={fieldError('repo')}>
            <TextInput value={repo} onChange={(event) => setRepo(event.target.value)} />
          </Field>
          <Field label="Branch" error={fieldError('branch')}>
            <TextInput value={branch} onChange={(event) => setBranch(event.target.value)} />
          </Field>
          <Field label="Path to the job YAML" error={fieldError('path')}>
            <TextInput className="mono" value={path} onChange={(event) => setPath(event.target.value)} />
          </Field>
        </div>
        {error && !onField && (
          <Note tone="error">
            {message}
            {error.problems.length > 0 && <ProblemList problems={error.problems} />}
          </Note>
        )}
        <div className="jobs-actions">
          <Button
            type="submit"
            variant="primary"
            disabled={repo.trim() === '' || branch.trim() === '' || path.trim() === ''}
            loading={change.isPending}
          >
            Read YAML and save
          </Button>
          <Button onClick={onDone}>Cancel</Button>
        </div>
      </form>
    </Card>
  )
}
