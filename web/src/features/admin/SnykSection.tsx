import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { ApiError } from '../../api/error'
import { Button, Card, ConfirmDialog, ErrorState, Field, Loading, Note, Select, TextInput, Time } from '../../ui'
import { snykRegions, useDeleteSnykConnection, useSaveSnykConnection, useSnykConnection, useTestSnykConnection } from './snykQueries'
import type { SnykConnection } from './snykQueries'
import './connections.css'

type Configured = Extract<SnykConnection, { configured: true }>

interface SnykFormProps {
  connection: Configured | null
  /** The last save error. It lives in the section: a stale save refetches the connection, which remounts this form. */
  error: ApiError | null
  onError: (error: ApiError | null) => void
}

function SnykForm({ connection, error, onError }: SnykFormProps) {
  const save = useSaveSnykConnection()
  const [region, setRegion] = useState(connection?.region ?? 'us')
  const [orgId, setOrgId] = useState(connection?.org_id ?? '')
  const [token, setToken] = useState('')

  async function submit(event: FormEvent) {
    event.preventDefault()
    const sentToken = token
    // The token never stays in the form, whatever the result.
    setToken('')
    onError(null)
    try {
      await save.mutateAsync({ version: connection?.version ?? 0, region, org_id: orgId.trim(), token: sentToken })
    } catch (failure) {
      onError(failure as ApiError)
    } finally {
      // The request body holds the token: do not leave it in the mutation cache.
      save.reset()
    }
  }

  return (
    <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
      <div className="conn-grid">
        <Field label="Region" hint="The Snyk region your organization lives in.">
          <Select value={region} onChange={(event) => setRegion(event.target.value)}>
            {snykRegions.map((option) => (
              <option key={option.value} value={option.value}>
                {option.label}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Organization ID" hint="The ID from the organization's settings in Snyk.">
          <TextInput autoComplete="off" spellCheck={false} value={orgId} onChange={(event) => setOrgId(event.target.value)} />
        </Field>
      </div>
      <Field
        label="API token"
        hint={
          connection
            ? 'Stored encrypted and never shown again. Changing the region needs the token again.'
            : 'Stored encrypted and never shown again.'
        }
      >
        <TextInput
          type="password"
          autoComplete="off"
          placeholder={connection ? 'Leave empty to keep the stored token' : undefined}
          value={token}
          onChange={(event) => setToken(event.target.value)}
        />
      </Field>
      {connection && (
        <p className="conn-hint">
          {connection.token_hint && (
            <>
              Stored token: <span className="mono">{`…${connection.token_hint}`}</span>.{' '}
            </>
          )}
          Last changed <Time iso={connection.updated_at} />.
        </p>
      )}
      {error && (
        <p className="conn-error" role="alert">
          {error.message}
        </p>
      )}
      <div className="conn-actions">
        <Button type="submit" variant="primary" loading={save.isPending}>
          Save
        </Button>
      </div>
    </form>
  )
}

/** Tests the stored token and shows the answer beside the button until the next test. */
function TestPanel() {
  const test = useTestSnykConnection()
  const result = test.data
  return (
    <div className="conn-test">
      <Button loading={test.isPending} onClick={() => test.mutate()}>
        Test
      </Button>
      {result?.ok && (
        <p className="conn-result" data-ok="true">
          {`Connected to ${result.org_name}`}
        </p>
      )}
      {result && !result.ok && (
        <p className="conn-result" data-ok="false" role="alert">
          {result.message || `Snyk refused the test with ${result.error_code || 'an error'}`}
        </p>
      )}
      {test.error && (
        <p className="conn-result" data-ok="false" role="alert">
          {errorMessage(test.error)}
        </p>
      )}
    </div>
  )
}

export function SnykSection() {
  const connection = useSnykConnection()
  const remove = useDeleteSnykConnection()
  const [removing, setRemoving] = useState(false)
  const [saveError, setSaveError] = useState<ApiError | null>(null)
  const configured = connection.data?.configured ? connection.data : null

  function confirmRemove() {
    if (configured) remove.mutate(configured.version)
    setRemoving(false)
  }

  return (
    <>
      <div className="conn-intro">
        <p>
          Steps that check images in Snyk, and scan gates that name snyk as a source, use this connection. There is one for the whole
          of Yumdrake. The token is stored encrypted and never shown again.
        </p>
      </div>
      {remove.error && <Note tone="error">{errorMessage(remove.error)}</Note>}
      {connection.isPending && <Loading />}
      {connection.error && <ErrorState error={connection.error} onRetry={() => void connection.refetch()} />}
      {connection.data && (
        <Card>
          {!configured && <p className="conn-hint">No Snyk connection yet. Add one so Yumdrake can read scan results from Snyk.</p>}
          {/* Keyed by the version so a save, or a change made by someone else, starts the form from the stored values. */}
          <SnykForm key={configured?.version ?? 'new'} connection={configured} error={saveError} onError={setSaveError} />
          {configured && (
            <div className="conn-actions">
              {/* Keyed by the version so a save starts the next test from a clean answer. */}
              <TestPanel key={configured.version} />
              <Button variant="danger" onClick={() => setRemoving(true)}>
                Remove
              </Button>
            </div>
          )}
        </Card>
      )}
      <ConfirmDialog
        open={removing}
        title="Remove the Snyk connection?"
        body="The stored token is deleted for good. Steps and gates that use Snyk fail until a connection is added again."
        confirmLabel="Remove connection"
        danger
        onConfirm={confirmRemove}
        onCancel={() => setRemoving(false)}
      />
    </>
  )
}
