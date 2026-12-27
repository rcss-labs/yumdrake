import { Fragment } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import type { EnvFile, Inventory, ServiceEnvironment, ServiceSummary, Toml } from '../../api/types'
import { Card, CodeBlock, FilterBar, SortHeader, useListView } from '../../ui'
import type { ListField } from '../../ui'
import { cx } from '../../ui/classnames'
import { servicePath } from '../service/servicePath'
import { AccountGroup, orderAccounts, SEPARATOR } from './AccountGroup'
import { healthText, lambdaText, selectorText } from './ServiceInventoryBlock'
import { environmentBlock } from './serviceYaml'
import '../../ui/DataTable.css'

interface ServiceRow {
  service: ServiceSummary
  environment: string
  block: ServiceEnvironment
}

type Account = Inventory['accounts'][number]

interface AccountServices {
  account: Account
  services: { service: ServiceSummary; environments: string[] }[]
}

/** A service in one account: what the list filters, sorts and shows one row for. */
interface ServiceListRow {
  account: Account
  service: ServiceSummary
  environments: string[]
  position: number
}

const COLUMN_COUNT = 6

const accountName = (account: Account) => account.name ?? account.aws_account

/** The kinds of AWS resource a service's blocks in these environments use. */
const resourceKinds: [string, (block: ServiceEnvironment) => boolean][] = [
  ['ECS', (block) => block.ecs_service !== ''],
  ['EC2', (block) => Boolean(block.ec2)],
  ['RDS', (block) => Boolean(block.rds)],
  ['Auto Scaling', (block) => Boolean(block.asg)],
  ['Lambda', (block) => Boolean(block.lambda)],
  ['EventBridge', (block) => Boolean(block.events)],
]

const resourcesOf = (row: ServiceListRow) =>
  resourceKinds.filter(([, uses]) => row.environments.some((environment) => uses(row.service.blocks[environment]!))).map(([name]) => name)

const fields: ListField<ServiceListRow>[] = [
  { key: 'position', label: 'As in git', kind: 'order', sort: (row) => row.position },
  { key: 'name', label: 'Service', sort: (row) => row.service.name },
  { key: 'environment', label: 'Environment', values: (row) => row.environments, sort: (row) => row.environments[0] },
  { key: 'account', label: 'Account', values: (row) => accountName(row.account), sort: (row) => accountName(row.account) },
  { key: 'resource', label: 'Resource', values: resourcesOf, empty: 'None', sort: (row) => resourcesOf(row).join(', ') || null },
  { key: 'envcount', label: 'Number of environments', kind: 'number', sort: (row) => row.environments.length },
]

function shortEcs(value: string) {
  const at = value.indexOf('service/')
  return at < 0 ? value : value.slice(at + 'service/'.length)
}

function shortEcr(value: string) {
  const at = value.indexOf('/')
  return at < 0 ? value : value.slice(at + 1)
}

function Short({ full, short }: { full: string; short: string }) {
  return (
    <span className="mono" title={full}>
      {short}
    </span>
  )
}

function hasEcs(block: ServiceEnvironment) {
  return block.ecs_service !== '' || block.ecr_repository !== ''
}

function names(files: { name: string }[] | null) {
  if (!files || files.length === 0) return <span className="inv-muted">none</span>
  return <span className="mono">{files.map((file) => file.name).join(SEPARATOR)}</span>
}

function VarList({ vars }: { vars: Record<string, string> | undefined }) {
  const entries = Object.entries(vars ?? {})
  if (entries.length === 0) return null
  return (
    <div>
      <dt>Vars</dt>
      <dd>
        <ul className="inv-file-list">
          {entries.map(([name, value]) => (
            <li key={name} className="mono">
              {`${name} = ${value}`}
            </li>
          ))}
        </ul>
      </dd>
    </div>
  )
}

function FileList({ title, files }: { title: string; files: (Toml | EnvFile)[] | null }) {
  if (!files || files.length === 0) return null
  return (
    <div>
      <dt>{title}</dt>
      <dd>
        <ul className="inv-file-list">
          {files.map((file) => (
            <li key={`${file.name}:${file.source}`} className="mono">
              {`${file.name}: ${file.source} → ${file.destination}`}
              {'source_account' in file && file.source_account ? ` (read with account ${file.source_account})` : ''}
            </li>
          ))}
        </ul>
      </dd>
    </div>
  )
}

function envRowId(account: string, service: string, environment: string) {
  return `service-env-${account}-${service}-${environment}`
}

function detailId(account: string, service: string, environment: string) {
  return `service-detail-${account}-${service}-${environment}`
}

function ServiceDetail({ row }: { row: ServiceRow }) {
  const { service, environment, block } = row
  return (
    <div className="inv-expanded">
      <dl className="inv-pairs">
        <div>
          <dt>Service</dt>
          <dd>
            <Link className="mono" to={servicePath(service.name)}>
              {service.name}
            </Link>
          </dd>
        </div>
        {hasEcs(block) ? (
          <>
            <div>
              <dt>ECS service</dt>
              <dd className="mono">{block.ecs_service}</dd>
            </div>
            <div>
              <dt>ECR repository</dt>
              <dd className="mono">{block.ecr_repository}</dd>
            </div>
          </>
        ) : block.ec2 || block.rds || block.asg || block.lambda || block.events ? null : (
          <div>
            <dt>ECS service</dt>
            <dd className="inv-muted">None: this service has no ECS service</dd>
          </div>
        )}
        {block.ec2 && (
          <div>
            <dt>EC2 instances</dt>
            <dd className="mono">{selectorText('EC2 instances', block.ec2)}</dd>
          </div>
        )}
        {block.rds && (
          <div>
            <dt>RDS databases</dt>
            <dd className="mono">{selectorText('RDS databases', block.rds)}</dd>
          </div>
        )}
        {block.asg && (
          <div>
            <dt>Auto Scaling groups</dt>
            <dd className="mono">{selectorText('Auto Scaling groups', block.asg)}</dd>
          </div>
        )}
        {block.lambda && (
          <div>
            <dt>Lambda function</dt>
            <dd className="mono">{lambdaText(block.lambda)}</dd>
          </div>
        )}
        {block.events && (
          <div>
            <dt>EventBridge rules</dt>
            <dd className="mono">{selectorText('EventBridge rules', block.events)}</dd>
          </div>
        )}
        {block.health && (
          <div>
            <dt>Health address</dt>
            <dd className="mono">{healthText(block.health)}</dd>
          </div>
        )}
        <VarList vars={block.vars} />
        <FileList title="Env files" files={block.env_files} />
        <FileList title="TOML files" files={block.tomls} />
      </dl>
      {service.source !== '' && (
        <CodeBlock label={`${service.file} · ${environment}`}>{environmentBlock(service.source, service, environment)}</CodeBlock>
      )}
    </div>
  )
}

/** The account whose group a link opens: the one named, else (old links) the one holding the environment, else the service. */
function resolveAccount(groups: AccountServices[], params: URLSearchParams) {
  const named = params.get('account')
  if (named) return named
  const service = params.get('service') ?? ''
  const environment = params.get('env') ?? ''
  const holder = groups.find(({ account, services }) =>
    services.some((entry) => entry.service.name === service && (environment === '' || entry.environments.includes(environment))) &&
    (environment === '' || account.environments.includes(environment)),
  )
  return holder?.account.aws_account ?? ''
}

export function ServicesTab({ inventory }: { inventory: Inventory }) {
  const [params, setParams] = useSearchParams()
  const list = useListView({
    fields,
    defaultSort: { key: 'position', direction: 'asc' },
    prefix: 'services-',
    text: (row) => row.service.name,
  })

  // Per account, the services that have a block in one of its environments (environments in the account's order).
  const everyService: ServiceListRow[] = inventory.accounts.flatMap((account) =>
    inventory.services.flatMap((service) => {
      const environments = account.environments.filter((environment) => service.blocks[environment])
      return environments.length === 0 ? [] : [{ account, service, environments, position: 0 }]
    }),
  )
  everyService.forEach((row, position) => {
    row.position = position
  })
  const shownServices = list.apply(everyService)
  const groups: AccountServices[] = orderAccounts(inventory.accounts, list.view.sort).flatMap((account) => {
    const services = shownServices.filter((row) => row.account === account)
    return services.length === 0 ? [] : [{ account, services }]
  })

  const openService = params.get('service') ?? ''
  const openEnvironment = params.get('env') ?? ''
  const openAccount = resolveAccount(groups, params)

  function toggleService(account: string, service: string, isOpen: boolean) {
    const next = new URLSearchParams(params)
    next.delete('env')
    if (isOpen) {
      next.delete('account')
      next.delete('service')
    } else {
      next.set('account', account)
      next.set('service', service)
    }
    setParams(next)
  }

  function toggleEnvironment(account: string, service: string, environment: string, isOpen: boolean) {
    const next = new URLSearchParams(params)
    next.set('account', account)
    next.set('service', service)
    if (isOpen) next.delete('env')
    else next.set('env', environment)
    setParams(next)
  }

  if (inventory.services.length === 0) {
    return (
      <Card flush>
        <p className="inv-empty">No services are defined in this commit.</p>
      </Card>
    )
  }

  return (
    <Card flush className="inv-services-card">
      <div className="inv-bar">
        <FilterBar list={list} rows={everyService} shown={shownServices.length} noun={['service', 'services']} searchLabel="Find a service" />
      </div>
      {groups.length === 0 ? (
        <p className="inv-empty">
          <strong>No service matches</strong>
          <br />
          Clear the search and the filters to see every service.
        </p>
      ) : (
        <div className="ui-table-scroll">
          <table className="ui-table inv-services-table" aria-label="Services by account" style={{ minWidth: 760 }}>
            <thead>
              <tr>
                {[
                  ['Service', 'name'],
                  ['Environment', 'environment'],
                  ['ECS service', undefined],
                  ['ECR repository', undefined],
                  ['Env files', undefined],
                  ['TOML files', undefined],
                ].map(([header, sortKey]) =>
                  sortKey ? (
                    <SortHeader key={header} header={header} sortKey={sortKey} sorting={list.sorting} />
                  ) : (
                    <th key={header} scope="col">
                      {header}
                    </th>
                  ),
                )}
              </tr>
            </thead>
            <tbody>
              {groups.map(({ account, services }) => (
                <Fragment key={account.aws_account}>
                  <tr className="ui-row-group">
                    <td colSpan={COLUMN_COUNT}>
                      <AccountGroup account={account} />
                    </td>
                  </tr>
                  {services.map(({ service, environments }) => {
                    const isServiceOpen = account.aws_account === openAccount && service.name === openService
                    const envIds = environments.map((environment) => envRowId(account.aws_account, service.name, environment))
                    return (
                      <Fragment key={service.name}>
                        {/* The button in the first cell is the keyboard and assistive-technology control; its click bubbles to the row, so a click anywhere on the row toggles exactly once. */}
                        <tr
                          className={cx('inv-row', isServiceOpen && 'ui-row-selected')}
                          onClick={() => toggleService(account.aws_account, service.name, isServiceOpen)}
                        >
                          <td>
                            <button
                              type="button"
                              className="inv-toggle mono inv-strong"
                              aria-expanded={isServiceOpen}
                              aria-controls={envIds.join(' ')}
                            >
                              {service.name}
                            </button>
                          </td>
                          <td className="mono">{environments.join(SEPARATOR)}</td>
                          <td />
                          <td />
                          <td />
                          <td />
                        </tr>
                        {isServiceOpen &&
                          environments.map((environment) => {
                            const row: ServiceRow = { service, environment, block: service.blocks[environment]! }
                            const isEnvOpen = environment === openEnvironment
                            const id = detailId(account.aws_account, service.name, environment)
                            return (
                              <Fragment key={environment}>
                                <tr
                                  id={envRowId(account.aws_account, service.name, environment)}
                                  className={cx('inv-row', 'inv-env-row', isEnvOpen && 'ui-row-selected')}
                                  onClick={() => toggleEnvironment(account.aws_account, service.name, environment, isEnvOpen)}
                                >
                                  <td className="inv-env-cell">
                                    <button type="button" className="inv-toggle mono" aria-expanded={isEnvOpen} aria-controls={id}>
                                      {environment}
                                    </button>
                                  </td>
                                  <td />
                                  <td>
                                    {row.block.ecs_service === '' ? (
                                      <span className="inv-muted">none</span>
                                    ) : (
                                      <Short full={row.block.ecs_service} short={shortEcs(row.block.ecs_service)} />
                                    )}
                                  </td>
                                  <td>
                                    {row.block.ecr_repository === '' ? (
                                      <span className="inv-muted">none</span>
                                    ) : (
                                      <Short full={row.block.ecr_repository} short={shortEcr(row.block.ecr_repository)} />
                                    )}
                                  </td>
                                  <td>{names(row.block.env_files)}</td>
                                  <td>{names(row.block.tomls)}</td>
                                </tr>
                                {isEnvOpen && (
                                  <tr id={id} className="inv-detail-row">
                                    <td colSpan={COLUMN_COUNT}>
                                      <ServiceDetail row={row} />
                                    </td>
                                  </tr>
                                )}
                              </Fragment>
                            )
                          })}
                      </Fragment>
                    )
                  })}
                </Fragment>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  )
}
