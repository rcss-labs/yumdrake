import { useState, type FormEvent } from 'react'
import { ApiError, errorMessage } from '../../api/client'
import type { JobDetail } from '../../api/types'
import { Button, Card, Field, Note, ProblemList, TextInput } from '../../ui'
import { useGeneralSettings } from '../settings/queries'
import { useRegisterJob } from './queries'

export type FieldName = 'repo' | 'branch' | 'path'

interface AddJobFormProps {
  onAdded: (job: JobDetail) => void
  onCancel: () => void
}

// The server names the field a validation message is about at the start of the message
// ('repo "x" must look like owner/name'); a message about anything else stays with the form.
export function fieldOf(error: ApiError): FieldName | undefined {
  if (error.status !== 400) {
    return undefined
  }
  const first = error.message.trim().split(/[\s_]/)[0]
  return first === 'repo' || first === 'branch' || first === 'path' ? first : undefined
}

export function AddJobForm({ onAdded, onCancel }: AddJobFormProps) {
  // Until a field is typed in it shows the value set in Admin, General, also when that arrives after the form opened.
  const defaults = useGeneralSettings().data
  const [typedRepo, setRepo] = useState<string>()
  const [typedBranch, setBranch] = useState<string>()
  const repo = typedRepo ?? defaults?.default_job_repo ?? ''
  const branch = typedBranch ?? (defaults?.default_job_branch || 'main')
  const [path, setPath] = useState('')
  const register = useRegisterJob()

  const submit = (event: FormEvent) => {
    event.preventDefault()
    register.mutate({ repo: repo.trim(), branch: branch.trim(), path: path.trim() }, { onSuccess: onAdded })
  }

  const error = register.error
  const onField = error ? fieldOf(error) : undefined
  const message = error ? errorMessage(error) : undefined
  const fieldError = (name: FieldName) => (onField === name ? message : undefined)

  return (
    <Card>
      <form className="jobs-form" onSubmit={submit} noValidate>
        <div>
          <h2>Add job</h2>
          <p className="jobs-sub">
            Point Yumdrake at a YAML file in GitHub. It reads and checks the file, builds the job&apos;s page from it, and re-reads it
            whenever the repository changes. The job&apos;s folder comes from the folder line in its YAML.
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
            <TextInput className="mono" value={path} placeholder="deploy/yumdrake.yaml" onChange={(event) => setPath(event.target.value)} />
          </Field>
        </div>
        {error && !onField && (
          <Note tone="error">
            {message}
            {error.problems.length > 0 && <ProblemList problems={error.problems} />}
          </Note>
        )}
        <div className="jobs-actions">
          <Button type="submit" variant="primary" disabled={repo.trim() === '' || path.trim() === ''} loading={register.isPending}>
            Read YAML and add job
          </Button>
          <Button onClick={onCancel}>Cancel</Button>
        </div>
      </form>
    </Card>
  )
}
