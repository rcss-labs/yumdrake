import { Fragment, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import type { Inventory, ServiceEnvironment, ServiceSummary } from '../../api/types'
import { Card, CodeBlock, SearchBox } from '../../ui'
import { cx } from '../../ui/classnames'
import { servicePath } from '../service/servicePath'
import { AccountGroup, SEPARATOR } from './AccountGroup'
import { environmentBlock } from './serviceYaml'
import '../../ui/DataTable.css'

interface ServiceRow {
  service: ServiceSummary
  environment: string
  block: ServiceEnvironment
}

type Entry = { kind: 'group'; account: Inventory['accounts'][number] } | ({ kind: 'service' } & ServiceRow)

const COLUMN_COUNT = 6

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

function names(files: { name: string }[] | null) {
  if (!files || files.length === 0) return <span className="inv-muted">none</span>
  return <span className="mono">{files.map((file) => file.name).join(SEPARATOR)}</span>
}

function FileList({ title, files }: { title: string; files: { name: string; source: string; destination: string }[] | null }) {
  if (!files || files.length === 0) return null
  return (
    <div>
      <dt>{title}</dt>
      <dd>
        <ul className="inv-file-list">
          {files.map((file) => (
            <li key={`${file.name}:${file.source}`} className="mono">
              {`${file.name}: ${file.source} → ${file.destination}`}
            </li>
          ))}
        </ul>
      </dd>
    </div>
  )
}

function detailId(row: ServiceRow) {
  return `service-detail-${row.service.name}-${row.environment}`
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
        <div>
          <dt>ECS service</dt>
          <dd className="mono">{block.ecs_service}</dd>
        </div>
        <div>
          <dt>ECR repository</dt>
          <dd className="mono">{block.ecr_repository}</dd>
        </div>
        <FileList title="Env files" files={block.env_files} />
        <FileList title="TOML files" files={block.tomls} />
      </dl>
      {service.source !== '' && (
        <CodeBlock label={`${service.file} · ${environment}`}>{environmentBlock(service.source, service, environment)}</CodeBlock>
      )}
    </div>
  )
}

export function ServicesTab({ inventory }: { inventory: Inventory }) {
  const [params, setParams] = useSearchParams()
  const [search, setSearch] = useState('')
  const openService = params.get('service') ?? ''
  const openEnvironment = params.get('env') ?? ''
  const needle = search.trim().toLowerCase()

  function toggle(row: ServiceRow, isOpen: boolean) {
    const next = new URLSearchParams(params)
    if (isOpen) {
      next.delete('service')
      next.delete('env')
    } else {
      next.set('service', row.service.name)
      next.set('env', row.environment)
    }
    setParams(next)
  }

  if (inventory.services.length === 0) {
    return (
      <Card flush>
        <p className="inv-empty">No services are defined in this commit.</p>
      </Card>
    )
  }

  // Account, then its environments in order, then the services that have a block there.
  const entries: Entry[] = inventory.accounts.flatMap((account) => {
    const rows: Entry[] = account.environments.flatMap((environment) =>
      inventory.services.flatMap((service) => {
        const block = service.blocks[environment]
        if (!block || !service.name.toLowerCase().includes(needle)) return []
        return [{ kind: 'service' as const, service, environment, block }]
      }),
    )
    return rows.length === 0 ? [] : [{ kind: 'group' as const, account }, ...rows]
  })

  return (
    <Card flush className="inv-services-card">
      <div className="inv-search">
        <SearchBox label="Find a service" value={search} onChange={setSearch} />
      </div>
      {entries.length === 0 ? (
        <p className="inv-empty">
          <strong>No service matches</strong>
          <br />
          Clear the search to see every service.
        </p>
      ) : (
        <div className="ui-table-scroll">
          <table className="ui-table inv-services-table" aria-label="Services by account" style={{ minWidth: 760 }}>
            <thead>
              <tr>
                {['Service', 'Environment', 'ECS service', 'ECR repository', 'Env files', 'TOML files'].map((header) => (
                  <th key={header} scope="col">
                    {header}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {entries.map((entry) => {
                if (entry.kind === 'group') {
                  return (
                    <tr key={`account:${entry.account.aws_account}`} className="ui-row-group">
                      <td colSpan={COLUMN_COUNT}>
                        <AccountGroup account={entry.account} />
                      </td>
                    </tr>
                  )
                }
                const isOpen = entry.service.name === openService && entry.environment === openEnvironment
                const id = detailId(entry)
                return (
                  <Fragment key={`${entry.environment}:${entry.service.name}`}>
                    {/* The button in the first cell is the keyboard and assistive-technology control; its click bubbles here, so a click anywhere on the row toggles exactly once. */}
                    <tr className={cx('inv-row', isOpen && 'ui-row-selected')} onClick={() => toggle(entry, isOpen)}>
                      <td>
                        <button
                          type="button"
                          className="inv-toggle mono inv-strong"
                          aria-expanded={isOpen}
                          aria-controls={id}
                        >
                          {entry.service.name}
                        </button>
                      </td>
                      <td className="mono">{entry.environment}</td>
                      <td>
                        <Short full={entry.block.ecs_service} short={shortEcs(entry.block.ecs_service)} />
                      </td>
                      <td>
                        <Short full={entry.block.ecr_repository} short={shortEcr(entry.block.ecr_repository)} />
                      </td>
                      <td>{names(entry.block.env_files)}</td>
                      <td>{names(entry.block.tomls)}</td>
                    </tr>
                    {isOpen && (
                      <tr id={id} className="inv-detail-row">
                        <td colSpan={COLUMN_COUNT}>
                          <ServiceDetail row={entry} />
                        </td>
                      </tr>
                    )}
                  </Fragment>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  )
}
