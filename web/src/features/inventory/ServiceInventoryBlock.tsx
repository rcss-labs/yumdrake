import { Link, useSearchParams } from 'react-router-dom'
import type { Service, ServiceEnvironment, TagSelector } from '../../api/types'
import { CodeBlock, Segmented } from '../../ui'
import { servicePath } from '../service/servicePath'
import './inventory.css'

/** One line saying what a tag selector finds, e.g. "EC2 instances with tags Role=jumphost in eu-central-1". */
/** One line naming the Lambda function (or, with functions:, the functions) an environment block has, e.g. "Lambda function orders in eu-west-1". */
export function lambdaText(lambda: { function?: string; functions?: string[]; region: string }): string {
  const functions = lambda.functions && lambda.functions.length > 0 ? lambda.functions : [lambda.function ?? '']
  return `Lambda ${functions.length > 1 ? 'functions' : 'function'} ${functions.join(', ')} in ${lambda.region}`
}

/** One line saying what a service's health block asks, e.g. 'Health address https://x/health must answer 200 and contain "ok"'. */
export function healthText(health: { url: string; expect_status?: number; expect_text?: string }): string {
  const text = health.expect_text ? ` and contain "${health.expect_text}"` : ''
  return `Health address ${health.url} must answer ${health.expect_status || 200}${text}`
}

export function selectorText(kind: string, selector: TagSelector): string {
  const tags = Object.entries(selector.tags ?? {}).map(([key, value]) => `${key}=${value}`)
  return `${kind} with tags ${tags.join(', ')} in ${selector.region}${selector.bus ? ` on bus ${selector.bus}` : ''}`
}

function SelectorLines({ block }: { block: ServiceEnvironment }) {
  return (
    <>
      {block.ec2 && <p className="mono">{selectorText('EC2 instances', block.ec2)}</p>}
      {block.rds && <p className="mono">{selectorText('RDS databases', block.rds)}</p>}
      {block.asg && <p className="mono">{selectorText('Auto Scaling groups', block.asg)}</p>}
      {block.lambda && <p className="mono">{lambdaText(block.lambda)}</p>}
      {block.events && <p className="mono">{selectorText('EventBridge rules', block.events)}</p>}
      {block.health && <p className="mono">{healthText(block.health)}</p>}
    </>
  )
}

function EnvironmentBlock({ name, block }: { name: string; block: ServiceEnvironment }) {
  const envFiles = block.env_files ?? []
  const tomls = block.tomls ?? []
  const vars = Object.entries(block.vars ?? {})
  return (
    <section className="inv-block" aria-label={name}>
      <h3 className="mono">{name}</h3>
      {block.ecs_service !== '' || block.ecr_repository !== '' ? (
        <dl className="inv-pairs">
          <div>
            <dt>ECS service</dt>
            <dd className="mono">{block.ecs_service}</dd>
          </div>
          <div>
            <dt>ECR repository</dt>
            <dd className="mono">{block.ecr_repository}</dd>
          </div>
        </dl>
      ) : block.ec2 || block.rds || block.asg || block.lambda || block.events ? null : (
        <p className="inv-empty-line">No ECS service: this service is not deployed to ECS.</p>
      )}
      <SelectorLines block={block} />
      {vars.length > 0 && (
        <div className="inv-files">
          <h4>Vars</h4>
          <ul>
            {vars.map(([varName, value]) => (
              <li key={varName} className="mono">{`${varName} = ${value}`}</li>
            ))}
          </ul>
        </div>
      )}
      <FileList title="Env files" emptyText="No env files" files={envFiles} />
      <FileList title="TOML files" emptyText="No TOML files" files={tomls} />
    </section>
  )
}

function FileList({
  title,
  emptyText,
  files,
}: {
  title: string
  emptyText: string
  files: { name: string; source: string; destination: string; source_account?: string }[]
}) {
  return (
    <div className="inv-files">
      <h4>{title}</h4>
      {files.length === 0 ? (
        <p className="inv-empty-line">{emptyText}</p>
      ) : (
        <ul>
          {files.map((file) => (
            <li key={`${file.name}:${file.source}`}>
              <span className="mono inv-strong">{file.name}</span>
              <span className="inv-file-line">
                <span className="inv-file-label">Source</span>
                <span className="mono">{file.source}</span>
                {file.source_account && <span>{`read with account ${file.source_account}`}</span>}
              </span>
              <span className="inv-file-line">
                <span className="inv-file-label">Destination</span>
                <span className="mono">{file.destination}</span>
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

export interface ServiceInventoryBlockProps {
  service: Service
  /** The environments in the order the inventory lists them; the object's key order is not meaningful. */
  environmentOrder: string[]
  /** Shows the service name (linked to its page) and its version rule above the blocks. The service page has them in its header. */
  withHeading?: boolean
}

/** What the inventory says about one service: its version rule, a block per environment and its file. The environment is `?env=`. */
export function ServiceInventoryBlock({ service, environmentOrder, withHeading = true }: ServiceInventoryBlockProps) {
  const [params, setParams] = useSearchParams()
  const environment = params.get('env') ?? ''
  const present = environmentOrder.filter((env) => env in service.environments)
  const shown = environment !== '' && present.includes(environment) ? [environment] : present
  const options = [{ value: '', label: 'All' }, ...present.map((env) => ({ value: env, label: env }))]

  function pick(value: string) {
    const next = new URLSearchParams(params)
    if (value === '') next.delete('env')
    else next.set('env', value)
    setParams(next)
  }

  return (
    <div className="inv-detail">
      {withHeading && (
        <div>
          <h2 className="mono">
            <Link to={servicePath(service.name)}>{service.name}</Link>
          </h2>
          <dl className="inv-pairs inv-rule">
            <div>
              <dt>Version pattern</dt>
              <dd className="mono">{service.versions.pattern}</dd>
            </div>
            <div>
              <dt>Sorted by</dt>
              <dd className="mono">{service.versions.sort}</dd>
            </div>
            <div>
              <dt>Versions offered</dt>
              <dd className="mono">{service.versions.limit}</dd>
            </div>
          </dl>
          {service.versions.from && (
            <p className="inv-empty-line">
              Versions are listed from <span className="mono">{service.versions.from}</span>
              {service.versions.account ? <> (account <span className="mono">{service.versions.account}</span>)</> : null}
            </p>
          )}
        </div>
      )}
      <Segmented label="Environment to show" options={options} value={shown.length === 1 && environment !== '' ? environment : ''} onChange={pick} />
      {shown.map((env) => {
        const block = service.environments[env]
        return block ? <EnvironmentBlock key={env} name={env} block={block} /> : null
      })}
      {service.source !== '' && <CodeBlock label={service.file}>{service.source}</CodeBlock>}
    </div>
  )
}
