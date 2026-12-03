import { useCan } from '../../api/hooks'
import { NoAccess } from '../../shell/NoAccess'
import { PageHeader } from '../../ui'
import { SecretsSection } from './SecretsSection'

/** The Secrets screen: view_secrets lists the references, manage_secrets (which includes it) also changes them. */
export function SecretsPage() {
  const can = useCan()
  if (!can('view_secrets')) return <NoAccess />
  return (
    <>
      <PageHeader title="Secrets" lead="References to secrets in AWS Secrets Manager that jobs may use by name. The values are never stored here." />
      <SecretsSection readOnly={!can('manage_secrets')} />
    </>
  )
}
