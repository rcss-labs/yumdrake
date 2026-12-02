<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/readme/yumdrake-dark.png">
    <img src="assets/readme/yumdrake-light.png" alt="Yumdrake" width="320">
  </picture>
</p>

<p align="center">
  <strong>Deployments described in YAML, planned before they run, and safe to undo.</strong>
</p>

<p align="center">
  <a href="https://github.com/rcss-labs/yumdrake/actions/workflows/ci.yml"><img src="https://github.com/rcss-labs/yumdrake/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--only-blue" alt="License: AGPL-3.0-only"></a>
  <img src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&amp;logoColor=white" alt="Go 1.27">
  <img src="https://img.shields.io/badge/React-19-61DAFB?logo=react&amp;logoColor=black" alt="React 19">
  <img src="https://img.shields.io/badge/PostgreSQL-state-4169E1?logo=postgresql&amp;logoColor=white" alt="PostgreSQL">
  <img src="https://img.shields.io/badge/Valkey-cache%20%26%20queue-DC382D?logo=redis&amp;logoColor=white" alt="Valkey">
</p>

<p align="center">
  <img src="https://img.shields.io/badge/deploys%20to-Amazon%20ECS-FF9900?logo=amazonecs&amp;logoColor=white" alt="Deploys to Amazon ECS">
  <img src="https://img.shields.io/badge/publishes-S3%20%2B%20CloudFront-569A31?logo=amazons3&amp;logoColor=white" alt="Publishes to S3 and CloudFront">
  <img src="https://img.shields.io/badge/runs%20on-Docker%20Compose%20%7C%20ECS%20Fargate-2496ED?logo=docker&amp;logoColor=white" alt="Runs on Docker Compose or ECS Fargate">
  <img src="https://img.shields.io/badge/infra-Terraform%20example-844FBA?logo=terraform&amp;logoColor=white" alt="Terraform example">
  <img src="https://img.shields.io/badge/sign--in-SAML%20SSO-6E7681" alt="SAML SSO">
</p>

---

## What Yumdrake is

**Yumdrake is a deployment orchestrator.** You describe *what* exists and *how* it is deployed in YAML files kept in Git, and Yumdrake turns a request like "deploy version 2.31.0 to staging" into an exact plan, runs it step by step across many services at once, and keeps a record you can restore from.

The name says how: **YUM** is a **Y**AML **U**nified **M**anifest. One set of YAML files is the single source of truth for every account, environment, service and job, instead of a scattered set of pipeline scripts, each with its own copy of the same settings.

It is built for the moment a deploy *matters*: many services, several AWS accounts, configuration that has to land before the new image starts, and people who need to see what will change before it changes.

### How a deploy works

```mermaid
flowchart LR
  G[(YAML in Git<br/>inventory + jobs)] --> P[Plan<br/>versions, config diffs, checks]
  P --> A{Approval<br/>when the label needs it}
  A --> R[Runners<br/>steps in parallel per service]
  R --> V[Verify<br/>health, URLs]
  R --> L[(Run log, audit,<br/>restore point)]
```

1. **The inventory** lists your AWS accounts, their environments and the services in each: ECS services, config files, frontend builds, CloudFront distributions.
2. **A job** is a list of steps (`copy-config`, `ecs-deploy`, `verify`, `s3-publish`, `run-code`, `cf-invalidation`, …) over groups of services, with the order expressed as dependencies, so independent work runs side by side.
3. **A run** starts with a **plan**: the exact image digests, every config file that will change (with its key names), every file a publish will replace, and the result of preflight checks. Nothing changes until the plan is good.
4. **Runners** carry the plan out, scale with the work, and survive restarts. Every step is logged live and can be read per step, per service or as one log.
5. **Restore** puts config and services back to how they were before a run, from the copies made when it was planned.

## What you get

| | |
| --- | --- |
| **Plans before changes** | Image digests pinned, config diffs by key, publish diffs by file, checks that fail early instead of half-way. |
| **Parallel by default** | Steps depend on each other per service, so a 20-service deploy does not wait for the slowest one at every stage. |
| **Safe rollback** | Restore puts back config files, task definitions and published sites from the copies made at planning time. |
| **Guardrails** | Approvals per environment label, freezes, per-label permissions, an audit log of every change, and refusal to touch an AWS account a job may not run in. |
| **Frontends too** | Fetch a build, build it in a throwaway Fargate task, publish to S3 with HTML last, and clear CloudFront. |
| **Secrets kept out** | Jobs refer to AWS Secrets Manager secrets by name; values never pass through Yumdrake and are masked in every log. |
| **Fits your team** | Web app and CLI, SAML SSO with group mapping, Slack notifications, runner autoscaling with scale-in protection. |

## Try it

With Docker and Compose installed, from the repository root:

```sh
make demo        # builds and starts the demo; the first build takes a few minutes
```

Open <http://localhost:18280> and sign in as `admin@demo.yumdrake.test` with the password `demo-admin-password`. The demo runs the real deployment steps against a local AWS emulator, so nothing real is touched, and it refuses to run anywhere but localhost. The sample frontend is built, published and checked for real too: open "Deploy the site" in the folder Frontend. Stop the demo with `make demo-down`.

The [Quick start](Yumdrake%20Docs/quick-start.md) goes through the demo and through a first real deployment with Docker Compose.

## How it is built

- **Orchestrator** (Go): the API, the web application and the engine that plans runs and moves them forward.
- **Runners** (Go): claim the steps of a run from a queue and carry them out, with leases so another runner takes over if one stops.
- **Web application** (React) and **CLI** (`yumdrake`): plan, run, approve, watch and restore.
- **PostgreSQL** for state and **Valkey** for the queue and live logs.

It runs with Docker Compose on one host, or on ECS Fargate with the [Terraform example](deploy/terraform/example).

## Documentation

The full documentation is in [Yumdrake Docs](Yumdrake%20Docs/README.md):

- [Introduction](Yumdrake%20Docs/introduction.md) and [Concepts](Yumdrake%20Docs/concepts.md)
- [Installation](Yumdrake%20Docs/installation.md), [Configuration](Yumdrake%20Docs/configuration.md) and the [YAML reference](Yumdrake%20Docs/yaml-reference.md)
- [How-to guides](Yumdrake%20Docs/README.md#do-things), the [CLI reference](Yumdrake%20Docs/cli-reference.md) and the [API reference](Yumdrake%20Docs/api-reference.md)
- [Operations](Yumdrake%20Docs/operations.md), [Security](Yumdrake%20Docs/security.md) and [Troubleshooting](Yumdrake%20Docs/troubleshooting.md)
- [Contributing](Yumdrake%20Docs/contributing.md)

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## License

Yumdrake is free software, licensed under the GNU Affero General Public License v3.0 only. See [LICENSE](LICENSE).
