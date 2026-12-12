# Yumdrake on one host with Docker Compose

This runs Yumdrake (orchestrator, runners, PostgreSQL, Valkey and an HTTPS front)
on a single machine with only Docker installed. It uses the same images as the
ECS setup and needs no AWS service of its own. Run every command below in this
directory (`deploy/compose`).

## 0. Get the files

A host with only Docker needs this directory. Download the source archive of
the release tag that matches `YUMDRAKE_VERSION` from
github.com/rcss-labs/yumdrake (Releases page), or clone it:

```sh
git clone --branch v1.0.0 https://github.com/rcss-labs/yumdrake.git
cd yumdrake/deploy/compose
```

The release workflow publishes the images to ghcr.io
(`ghcr.io/rcss-labs/yumdrake-orchestrator:<tag>` and `...-runner:<tag>`) on each
version tag. With no published release, build them from a checkout with
`make images` and tag them, then set `YUMDRAKE_IMAGE_REPO=local` and
`YUMDRAKE_VERSION=dev` in `.env`:

```sh
docker tag yumdrake-orchestrator:dev local/yumdrake-orchestrator:dev
docker tag yumdrake-runner:dev local/yumdrake-runner:dev
```

## 1. Prerequisites

- Docker Engine with Docker Compose v2.24 or newer (`docker compose version`).
- A DNS name (for example `yumdrake.example.com`) that points at this host.
- Ports 80 and 443 open to the internet (or at least to Let's Encrypt for the
  certificate check on port 80). For a host that is not reachable from the
  internet, see "Without the HTTPS front" below.
- `openssl` to generate secrets.

## 2. Fill in `.env`

```sh
cp .env.example .env
chmod 600 .env
```

Edit `.env` and replace every `<placeholder>`:

- `YUMDRAKE_PUBLIC_HOST` is the DNS name; `YUMDRAKE_PUBLIC_URL` is
  `https://` plus the same name. They must match. If `YUMDRAKE_HTTPS_PORT` is
  not 443, the URL must include the port (`https://<host>:8443`), or sign-in
  fails with an origin error.
- `YUMDRAKE_VERSION` is the release tag to run (for example `v1.0.0`).
- Generate each secret and paste it in:
  - `openssl rand -hex 24` for `YUMDRAKE_DATABASE_PASSWORD` (the owner, seen
    only by PostgreSQL and the one-off `migrate` service) and again, each a
    different value, for `YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD`,
    `YUMDRAKE_RUNNER_DATABASE_PASSWORD`, `YUMDRAKE_ORCHESTRATOR_VALKEY_PASSWORD`
    and `YUMDRAKE_RUNNER_VALKEY_PASSWORD`.
  - `openssl rand -base64 32` for each of `YUMDRAKE_LOCAL_SECRET_KEY`,
    `YUMDRAKE_LOCAL_SHARED_SECRET_KEY` and `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY`
    (a different value each). Each service gets only its own.
  - `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY` is the runner key's public key: run
    `docker run --rm -e YUMDRAKE_LOCAL_RUNNER_SECRET_KEY=<the runner key>
    <repo>/yumdrake-runner:<tag> local-deploy-public-key` and paste the output.

**Back up the three secret keys somewhere safe, apart from the data.**
They encrypt stored connections, config copies and log archives. If one is lost,
what it encrypted is unreadable, and changing it later has the same effect.
Upgrading from a release with a single key means entering the connections again. `.env` is
git-ignored; never commit it.

## 3. Start

```sh
docker compose up -d --wait
docker compose ps
```

`.env` sets `COMPOSE_FILE=compose.yaml:compose.tls.yaml`, so this starts the
Caddy front too. Caddy fetches a certificate for your host name on first start
(this can take a minute). Every service must show `healthy`. If one does not,
see Troubleshooting.

## 4. Create the first admin

The password is read from the terminal and never appears on a command line:

```sh
read -rp "Email: " ADMIN_EMAIL
read -rp "Name: " ADMIN_NAME
read -rs -p "Password: " ADMIN_PASSWORD; echo
printf '%s\n' "$ADMIN_PASSWORD" | docker compose exec -T orchestrator \
  /yumdrake-orchestrator create-admin --email "$ADMIN_EMAIL" --name "$ADMIN_NAME"
unset ADMIN_PASSWORD
```

## 5. Sign in and set up

Open `https://<your host name>` and sign in with the admin. Then, in the web
application:

1. Connect your AWS accounts (the AWS credentials of this host are described
   under "AWS access" below).
2. Connect GitHub.
3. Set the inventory source.

## The assistant (optional)

The assistant answers questions about runs and plans for people with the
`use_assistant` grant. It is a separate service and is off by default, so an
existing installation is unchanged until you opt in. To turn it on, add these to
`.env`:

- `COMPOSE_PROFILES=assistant` starts the `assistant` service.
- `YUMDRAKE_ASSISTANT_DATABASE_PASSWORD` is the password of the assistant's
  database role (`yumdrake_assistant`). Generate it as the other database
  passwords are (`openssl rand -hex 24`). Only PostgreSQL, the `migrate` service
  and the assistant see it.
- `YUMDRAKE_ASSISTANT_SHARED_KEY` is the key the orchestrator and the assistant
  share. Generate it with `openssl rand -base64 32`. Only those two services see
  it.
- `YUMDRAKE_ASSISTANT_URL=http://assistant:8090` tells the orchestrator where the
  assistant is. The address stays on the Compose network; the assistant publishes
  no port.

Then run `docker compose up -d --wait`, as in section 3. The assistant starts
after `migrate` and a healthy orchestrator, and applies its own database
migrations when it starts. A model provider outside AWS takes its key in `.env`
as `YUMDRAKE_ASSISTANT_ANTHROPIC_API_KEY`, `YUMDRAKE_ASSISTANT_OPENAI_API_KEY` or
`YUMDRAKE_ASSISTANT_GEMINI_API_KEY`.

The assistant does nothing until an administrator turns it on and grants
`use_assistant`; see [Turn on the assistant](../../Yumdrake%20Docs/how-to/turn-on-the-assistant.md).

## Storage

Everything Yumdrake keeps is on named volumes (project name `yumdrake-compose`, so
`yumdrake-compose_<volume>`). The directories inside the containers are fixed.

| Volume | Service | Path in the container | Holds | Encrypted by Yumdrake |
| --- | --- | --- | --- | --- |
| `postgres-data` | postgres | `/var/lib/postgresql` | the database: runs, settings, connections | Stored connections only |
| `valkey-data` | valkey | `/data` | cache and wake-up signals | No (disposable) |
| `artifacts` | runner (all replicas) | `/var/lib/yumdrake/artifacts` (`YUMDRAKE_ARTIFACT_DIR`) | config copies of deployments; deleted after 30 days | Yes |
| `log-archive` | orchestrator | `/var/lib/yumdrake/log-archive` (`YUMDRAKE_LOG_ARCHIVE_DIR`) | archived run logs | Yes |
| `caddy-data` | caddy | `/data` | certificates and the ACME account | No |
| `caddy-config` | caddy | `/config` | Caddy's saved configuration | No |

The encryption keys are `YUMDRAKE_LOCAL_SECRET_KEY`, `YUMDRAKE_LOCAL_SHARED_SECRET_KEY`
and `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY`. `docker compose down -v`
deletes all of these.

## AWS access

Yumdrake's two services use the AWS SDK default credential chain, so there are
two supported ways on a single host:

- **An instance role** on the host (for example an EC2 instance profile).
  Leave all `YUMDRAKE_*_AWS_*` variables in `.env` empty. Both services then
  share the host's role, so the role must be allowed to assume the discovery
  roles and the deployment roles. Prefer the second way when you can: it keeps
  the two identities apart.
- **An access key per service**, each for a dedicated IAM user, in `.env`:
  `YUMDRAKE_ORCHESTRATOR_AWS_ACCESS_KEY_ID` and `..._SECRET_ACCESS_KEY` for the
  orchestrator, `YUMDRAKE_RUNNER_AWS_ACCESS_KEY_ID` and `..._SECRET_ACCESS_KEY`
  for the runners. The orchestrator's user may assume only discovery roles; the
  runner's user may assume only deployment roles. Never give both services the
  same user.

`YUMDRAKE_AWS_REGION` and `YUMDRAKE_AWS_ENDPOINT_URL` are optional. Empty values
are ignored by the SDK, so leaving a variable empty is safe.

## Without the HTTPS front

For a host behind your own proxy or load balancer, set
`COMPOSE_FILE=compose.yaml` in `.env`. The orchestrator then publishes
`YUMDRAKE_HTTP_BIND:YUMDRAKE_HTTP_PORT` (default `127.0.0.1:8080`), and
`YUMDRAKE_PUBLIC_URL` must be the address people use through your proxy
(`https://` is required except for `localhost`). Make the proxy pass the event
stream through unbuffered. Also set `YUMDRAKE_TRUSTED_PROXIES` on the
orchestrator (add it to its `environment`) to your proxy's address or range, so
the sign-in limits count the real client and not the proxy. With the HTTPS
front, `compose.tls.yaml` sets it to Caddy's fixed address
(`172.29.77.10` in the fixed subnet `172.29.77.0/24`); change all three
together if that subnet clashes with a network on your host. `make compose-check` picks another subnet for its own run when a Docker network on the host already uses it, and names the network in the way.

## Who holds which credential

`postgres` and the one-off `migrate` service alone see the database owner's
password. The orchestrator and the runner connect to PostgreSQL as their own
roles and to Valkey as their own users, each with its own password; Valkey runs
with its default user off. Each service also gets only its own local secret
keys. Compose starts `migrate` first on every `docker compose up`, and the
services wait for it.

## Upgrade, backup, restore

See [Operations](../../Yumdrake%20Docs/operations.md#upgrades) in the documentation, and
[Installation](../../Yumdrake%20Docs/installation.md#docker-compose) for the whole setup. In short: change
`YUMDRAKE_VERSION`, then
`docker compose pull --ignore-buildable && docker compose up -d --build`. The
`--build` is needed with the HTTPS front: Caddy is built locally
(`yumdrake-caddy:local`, never published), so `pull` must skip it. For images in
a private ghcr.io package, run `docker login ghcr.io` first.

## Logs

```sh
docker compose logs -f orchestrator
docker compose logs --tail 100 runner caddy
```

## Metrics and traces (optional)

`compose.observability.yaml` is an overlay for local testing. It adds an
OpenTelemetry Collector that logs the traces, and Prometheus, which scrapes the
orchestrator's metrics. It is not for production.

```sh
docker compose -f compose.yaml -f compose.observability.yaml up -d
docker compose -f compose.yaml -f compose.observability.yaml logs -f otel-collector
```

Prometheus answers on `http://127.0.0.1:9090` (set `YUMDRAKE_PROMETHEUS_PORT` in `.env`
to change it). With the overlay the orchestrator serves Prometheus metrics, and the orchestrator and runner send one trace per run. Nothing else is
published, and `compose.yaml` itself is unchanged.

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| `required variable ... is missing a value` | A variable in `.env` is unset. Compare with `.env.example`. |
| `docker compose` rejects `!reset` | Compose is older than v2.24. Upgrade Docker. |
| The browser warns about the certificate, or Caddy logs an ACME error | The DNS name does not point at this host, or ports 80/443 are not reachable. Check `docker compose logs caddy`. |
| Sign-in fails with an origin error | `YUMDRAKE_PUBLIC_URL` does not match the address in the browser. |
| `orchestrator` stays `starting` or unhealthy | `docker compose logs orchestrator`. A wrong database or Valkey password shows there. |
| Runners wait for the schema | The orchestrator has not finished its migrations; wait, or read its log. |
| Encrypted data cannot be read after a restore | One of the three local secret keys is not the one used when the data was written. |

## Try the demo

The demo is a self-contained Yumdrake on your own machine for trying it out. It
is not the setup above: it builds the images from this checkout, needs no DNS
name, no secrets and no real AWS. It brings its own local AWS (Floci), with two
accounts holding services that really run in containers, and the runner runs the
real deployment steps against it. Docker with Compose v2.24 or newer is all it
needs. Run these from the repository root.

Start it (the first build takes a few minutes):

```sh
make demo
```

Open http://localhost:18280 and sign in as one of these (the passwords are
public, see "Why it refuses to run elsewhere"):

| Person | Email | Password | May |
| --- | --- | --- | --- |
| Admin | `admin@demo.yumdrake.test` | `demo-admin-password` | everything |
| Deployer | `deployer@demo.yumdrake.test` | `demo-deployer-password` | plan, run, cancel and restore in `dev` and `qa`, approve `prod`, read logs |
| Viewer | `viewer@demo.yumdrake.test` | `demo-viewer-password` | look only |

It comes with three environments (`dev` and `qa` in one AWS account, `prod` in
another), three ECS services (`web`, `api`, `worker`), a website (`site`) and eight jobs,
read from a fake GitHub that the `demo` service serves. In the local AWS every service runs
version 1.4.1; images for 1.4.2 and a 1.4.3 of the `api` exist, and the 1.4.3
image exits at once, so you can see a deployment succeed and one fail. Every
environment has buckets with env files and a TOML, so a plan shows which keys of
a file change.

The website is the demo of the frontend steps. "Deploy the site" (folder
Frontend) gets a zip and a config file from a build bucket, builds a page in a
real one-off container (`run-code`, image `curlimages/curl:8.23.0`, which Docker
pulls the first time), publishes it to the environment's site bucket, invalidates
its distribution and asks the page back (`verify` with a `url`). For that,
`compose.demo.yaml` gives the runner the workspace bucket and the `run-code`
settings, and `demo.env` gives the orchestrator and the runner the access key of
the demo's platform account (see [Demo variables](../../Yumdrake%20Docs/configuration.md#demo-variables)).
The demo helper serves the published page at `http://demo:9000/site/<env>/`,
because the local AWS keeps another account's bucket from anonymous readers.

The local AWS keeps its state in a volume (`floci-data`), so recreating the
`floci` container keeps the seeded resources, such as the site's distribution
that "Deploy the site" clears the cache of. `make demo-down` deletes the volume.

Open the job "Deploy the whole platform" (or "Deploy the web frontend"), choose
an environment, pick a version in the version picker, plan, read the plan and
start. To see a failure, open "Choose services" and set the `api` to 1.4.3: the
run ends partly succeeded, "What failed" names the `api` and the exit code, and
"Restore" puts the other services back. Or use the command line tool (build it
with `make build`; it is `bin/yumdrake`):

```sh
export YUMDRAKE_SERVER=http://localhost:18280
bin/yumdrake login
bin/yumdrake run deploy-all --env dev --set all=1.4.2 --watch
```

The demo also runs the assistant with the `fake` provider. Its answers come from a
script file (`deploy/compose/demo/assistant-scripts.json`), not from a model, so
no provider key is needed. A question matching `Explain why this run failed`
gets a scripted answer that reads the run's log; a question matching
`Summarise this plan` gets a scripted risk note; any other question gets a short
default answer. The demo turns the assistant on for its labels and grants
`use_assistant` to the demo's operator group. The fake provider works only when
`YUMDRAKE_ASSISTANT_ALLOW_FAKE=true`, which only the demo sets.

Starting the demo seeds the local AWS and takes a few minutes after the images
are built. The demo's Floci is published on `127.0.0.1:18566` (loopback only),
because the Docker daemon must pull the task images through it; demo-check uses
`127.0.0.1:18666`. It is an unauthenticated emulator with the Docker socket
mounted, so never expose it beyond loopback. Its ECS tasks and image
registry are containers Compose does not know about (named `floci-aws-*`); they
are on the demo's Compose network, so `make demo-down` removes exactly those and
the development Floci's are never touched.

Stop it and delete its data (this touches only the Compose project
`yumdrake-demo`):

```sh
make demo-down
```

`make demo-check` runs the demo for real on another port and project
(`yumdrake-demo-check`, port 18380) and checks the sign-ins, the permissions,
the version lists, a failure (the crashing version), a restore and a deployment
in the local AWS through the API and the command line tool, then a browser test
(`web/e2e/demo.spec.ts`). It needs Node and Chromium for that last step.

### Why it refuses to run elsewhere

The demo uses a public encryption key and public passwords, all committed to
this repository. Both services therefore refuse that key unless
`YUMDRAKE_ENV=dev`, and the orchestrator refuses `YUMDRAKE_ENV=dev` unless
`YUMDRAKE_PUBLIC_URL` is on `localhost` or `127.0.0.1`. A demo copied to a
server does not start. Never put the demo's values into a real setup.
