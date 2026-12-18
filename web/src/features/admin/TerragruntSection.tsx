import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { TerragruntPlanRetention, TerragruntSettings } from '../../api/types'
import { Button, Card, ErrorState, Field, Loading, Note, Segmented, TextInput, Time } from '../../ui'
import { useSaveTerragruntSettings, useTerragruntSettings } from '../settings/queries'
import type { TerragruntSettingsInput } from '../settings/queries'
import './connections.css'

const secondsPerMinute = 60

/** The lines of a list field: each one trimmed, blank lines dropped. */
function linesOf(text: string): string[] {
  return text
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line !== '')
}

function TerragruntForm({ settings }: { settings: TerragruntSettings }) {
  const save = useSaveTerragruntSettings()
  const [image, setImage] = useState(settings.image)
  const [otherImages, setOtherImages] = useState(settings.other_images.join('\n'))
  const [runLocations, setRunLocations] = useState(settings.run_locations.join('\n'))
  const [planMinutes, setPlanMinutes] = useState(String(settings.plan_timeout_seconds / secondsPerMinute))
  const [approvalMinutes, setApprovalMinutes] = useState(String(settings.approval_timeout_seconds / secondsPerMinute))
  const [applyMinutes, setApplyMinutes] = useState(String(settings.apply_timeout_seconds / secondsPerMinute))
  const [parallelism, setParallelism] = useState(String(settings.max_parallelism))
  const [retention, setRetention] = useState<TerragruntPlanRetention>(settings.plan_retention)
  const [error, setError] = useState('')
  const [saved, setSaved] = useState(false)

  async function submit(event: FormEvent) {
    event.preventDefault()
    setError('')
    setSaved(false)
    const body: TerragruntSettingsInput = {
      image: image.trim(),
      other_images: linesOf(otherImages),
      run_locations: linesOf(runLocations),
      plan_timeout_seconds: Math.round(Number(planMinutes) * secondsPerMinute),
      approval_timeout_seconds: Math.round(Number(approvalMinutes) * secondsPerMinute),
      apply_timeout_seconds: Math.round(Number(applyMinutes) * secondsPerMinute),
      max_parallelism: Number(parallelism),
      plan_retention: retention,
    }
    try {
      await save.mutateAsync(body)
      setSaved(true)
    } catch (failure) {
      setError(errorMessage(failure))
    }
  }

  return (
    <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
      <Field label="Image" hint="Terragrunt with Terraform or OpenTofu, pinned by digest: repository@sha256:…">
        <TextInput value={image} autoComplete="off" spellCheck={false} onChange={(event) => setImage(event.target.value)} />
      </Field>
      {image.trim() === '' && <Note tone="warning">Terragrunt steps fail their plan until an image is set.</Note>}
      <Field label="Other allowed images" hint="One per line, each pinned by digest. A step may name one of them with image:.">
        <textarea
          className="conn-textarea"
          autoComplete="off"
          spellCheck={false}
          value={otherImages}
          onChange={(event) => setOtherImages(event.target.value)}
        />
      </Field>
      <Field
        label="Allowed run locations"
        hint="One per line. Their task role is the AWS identity Terraform runs as. Credentials never come from here."
      >
        <textarea
          className="conn-textarea"
          autoComplete="off"
          spellCheck={false}
          value={runLocations}
          onChange={(event) => setRunLocations(event.target.value)}
        />
      </Field>
      <div className="conn-grid">
        <Field label="Plan timeout" hint="Minutes, 1 to 360">
          <TextInput type="number" min={1} max={360} value={planMinutes} onChange={(event) => setPlanMinutes(event.target.value)} />
        </Field>
        <Field label="Approval timeout" hint="Minutes, 5 to 10080">
          <TextInput type="number" min={5} max={10080} value={approvalMinutes} onChange={(event) => setApprovalMinutes(event.target.value)} />
        </Field>
        <Field label="Apply timeout" hint="Minutes, 1 to 360">
          <TextInput type="number" min={1} max={360} value={applyMinutes} onChange={(event) => setApplyMinutes(event.target.value)} />
        </Field>
      </div>
      <Field label="Max parallelism" hint="Passed as --parallelism for all: true. From 1 to 64.">
        <TextInput type="number" min={1} max={64} value={parallelism} onChange={(event) => setParallelism(event.target.value)} />
      </Field>
      <div className="ui-field">
        {/* The group carries the same name for screen readers; this is the visible caption. */}
        <span className="ui-field-label" aria-hidden="true">
          Plan file retention
        </span>
        <Segmented
          label="Plan file retention"
          value={retention}
          onChange={(value) => setRetention(value as TerragruntPlanRetention)}
          options={[
            { value: 'run', label: 'Delete at the end of the run' },
            { value: 'leg', label: 'Delete at the end of the step' },
          ]}
        />
      </div>
      {settings.updated_at && (
        <p className="conn-hint">
          Last changed {settings.updated_by && `by ${settings.updated_by} `}at <Time iso={settings.updated_at} />
        </p>
      )}
      {saved && <p className="conn-saved" role="status">Settings saved</p>}
      {error && <Note tone="error">{error}</Note>}
      <div className="conn-actions">
        <Button type="submit" variant="primary" loading={save.isPending}>
          Save
        </Button>
      </div>
    </form>
  )
}

export function TerragruntSection() {
  const settings = useTerragruntSettings()
  return (
    <>
      <div className="conn-intro">
        <p>
          What Terragrunt steps may use: the image they run in, the run locations they may name, their timeouts and how long plan files
          are kept. Steps hold no credentials of their own.
        </p>
      </div>
      {settings.isPending && <Loading />}
      {settings.error && <ErrorState error={settings.error} onRetry={() => void settings.refetch()} />}
      {settings.data && (
        <Card>
          <TerragruntForm settings={settings.data} />
        </Card>
      )}
    </>
  )
}
