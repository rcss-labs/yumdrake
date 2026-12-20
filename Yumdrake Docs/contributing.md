# Contributing

Yumdrake is free software under the MIT License. By contributing you agree that your contribution is licensed under the same terms. Do not submit code you do not have the right to license that way.

## What is where

| Path | Holds |
| --- | --- |
| `cmd/orchestrator`, `cmd/runner` | The two services. |
| `cmd/yumdrake-validate` | The offline YAML checker. It uses the server's own `internal/spec`. |
| `cli/` | The `yumdrake` command line tool: its own Go module (`cli/go.mod`) that imports nothing from the server, so it is built, tested and released on its own. |
| `cmd/yumdrake-demo` | The helper that seeds the demo. |
| `internal/` | The code: `api`, `engine`, `store`, `spec`, `steps`, `runner`, `config`, and more. |
| `web/` | The React and TypeScript web application, built with Vite. |
| `deploy/` | Dockerfiles, the Compose setup and the Terraform example. |
| `schemas/` | JSON Schemas for editors. |
| `test/` | Test helpers and the end-to-end tests. |
| `scripts/` | The smoke, Compose, demo and Floci scripts. |

The web application's How-to and Steps and blocks screens read the files of `Yumdrake Docs/how-to/` and `yaml-reference.md` as they are. A new guide, a new step action (a new value of `use` in `schemas/steps.schema.json`), a new job-level block (a mapping or list key of `schemas/job.schema.json`) or a new block of a service environment must also be listed in `web/src/docs/catalog.ts`; `web/src/docs/catalog.test.ts` fails until it is (or until the test names it as part of the file's structure). It does not notice a new optional block on a step: add that to the catalog by hand.

## Set up

You need:

- Go (the version in `go.mod`).
- Docker with Compose v2.24 or newer.
- Node 26 or newer and npm, for the web application.
- `golangci-lint` v2 (CI uses v2.15.0).
- Terraform, only for `make tf-check`.

```sh
git clone https://github.com/rcss-labs/yumdrake.git
cd yumdrake
make web-install     # once per clone
make dev-up          # PostgreSQL, Valkey and Floci, waits until healthy
make build           # bin/yumdrake, bin/yumdrake-validate, bin/yumdrake-orchestrator, bin/yumdrake-runner
```

`make dev-up` publishes PostgreSQL on `localhost:5432` (database, user and password `yumdrake`), Valkey on `localhost:6379` and Floci, a local AWS emulator for STS, IAM, ECR, ECS, S3 and KMS, on `localhost:4577`. `make dev-down` stops them and deletes their volumes.

Run the services against them:

```sh
export YUMDRAKE_DATABASE_URL='postgres://yumdrake:yumdrake@localhost:5432/yumdrake?sslmode=disable'
export YUMDRAKE_VALKEY_ADDR=localhost:6379
export YUMDRAKE_PUBLIC_URL=http://localhost:8080
# Local secret keys, kept the same between runs; each service gets only its own.
export YUMDRAKE_LOCAL_SHARED_SECRET_KEY="$(openssl rand -base64 32)"
RUNNER_KEY="$(openssl rand -base64 32)"

# The orchestrator: its own key, the shared key and the runner's public key.
YUMDRAKE_LOCAL_SECRET_KEY="$(openssl rand -base64 32)" \
YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY="$(YUMDRAKE_LOCAL_RUNNER_SECRET_KEY=$RUNNER_KEY bin/yumdrake-runner local-deploy-public-key)" \
  bin/yumdrake-orchestrator   # serves on :8080 and applies migrations
# The runner: the shared key and its own key.
YUMDRAKE_LOCAL_RUNNER_SECRET_KEY=$RUNNER_KEY bin/yumdrake-runner   # health endpoint on 127.0.0.1:8081
```

To work on the web application, run the orchestrator on 8080 and `npm --prefix web run dev`. The dev server proxies `/api` and `/saml` to it. Sign-in from `http://localhost:5173` answers 403 unless the orchestrator has `YUMDRAKE_PUBLIC_URL=http://localhost:5173`, because writes are checked against the public URL.

### Fake steps

`YUMDRAKE_ENV=dev YUMDRAKE_FAKE_STEPS=true bin/yumdrake-runner` makes every step action pretend. Resolving and revalidating stay real, so a run still needs AWS access (Floci works), a GitHub connection and an artifact setting. The version you choose decides how a fake step ends (for a step that deploys no version, the service's name does): a version containing `fail` fails, `unknown` ends unknown, `slow` takes 30 seconds, anything else succeeds after about two seconds. An environment whose name contains `stale` fails revalidation.

## `make` targets

Run `make help` for the list.

| Target | Does |
| --- | --- |
| `build` | Builds the web application, embeds it, and builds the four binaries into `bin/`. The CLI is built from the `cli/` module. |
| `cli-dist` | Cross-compiles the CLI (module `cli/`) for Linux and macOS, amd64 and arm64, into `cli/dist/` with checksums. `make cli-dist VERSION=v0.1.0` sets the version it reports. |
| `lint` | `gofmt`, `go vet` and `golangci-lint` for the server module (not `cli/`), run with the integration, floci and e2e build tags so tagged test files are linted too. |
| `test` | Unit tests of the server module with the race detector (not `cli/`). |
| `cli-lint`, `cli-test` | The same checks and tests inside the `cli/` module. |
| `dev-up`, `dev-down` | Start and stop local PostgreSQL, Valkey and Floci. |
| `test-integration` | Integration tests against the local services. |
| `test-floci` | Integration and Floci tests (needs Docker for ECS and ECR). |
| `floci-clean` | Removes the `floci-aws-*` containers the development Floci created. |
| `test-e2e` | End-to-end tests: an in-process orchestrator and runners, fake steps and a fake GitHub. |
| `images` | Builds the two images, tagged `:dev`. |
| `smoke` | Builds and starts the Compose `app` profile and checks it is healthy. |
| `compose-check` | Runs the production Compose setup for real: sign-in, restart, the HTTPS front. |
| `demo`, `demo-down`, `demo-check` | The demo, and a script that exercises it end to end. |
| `tf-check` | `terraform fmt -check` and `terraform validate` of the example. Never plans or applies; needs no credentials. |
| `test-critical`, `test-integration-critical`, `test-e2e-critical`, `web-test-critical` | The critical tier of the tests below (see "Critical and full tests"). |
| `web-install`, `web-lint`, `web-test`, `web-build`, `web-e2e` | The web application: install, lint and type-check, unit tests, production build, browser test. |

## Tests

| Layer | Command | What it covers |
| --- | --- | --- |
| Unit | `make test` | Pure logic with no services. |
| Integration | `make dev-up`, then `make test-integration` | Code against real PostgreSQL and Valkey (build tag `integration`). |
| Floci | `make dev-up`, then `make test-floci` | Real AWS client calls against Floci (build tag `floci`). The helpers in `test/awstest` seed accounts, roles, buckets, images and services, and offer a proxy that records calls and injects failures. Floci keeps its state in memory: restart it for a clean slate. |
| End to end | `make test-e2e` | An in-process orchestrator and runners with fake steps and a fake GitHub (build tag `e2e`). With `YUMDRAKE_TEST_AWS_ENDPOINT` set in the environment it also runs the Floci planning tests. |
| Web unit | `make web-test` | Components and hooks with Vitest. |
| Browser | `make web-e2e` | Playwright in Chromium against the real orchestrator binary. Install the browser once with `(cd web && npx playwright install chromium)`. |
| System | `make smoke`, `make compose-check`, `make demo-check` | The images, the Compose setup and the demo, for real. They need Docker. |

Write a test first for a bug fix or a change in behaviour, watch it fail for the right reason, and then make it pass. Test what a person or a caller can observe, not how the code is arranged. A refactor that existing tests already cover needs no new test.

### Critical and full tests

Every pull request runs only the critical tests. The commands above run every test; the full suite runs by hand and nightly (`.github/workflows/full.yml`). A test is critical only when its file is on an allow-list, so a new test is full-only until someone lists it:

- Go: the rows of the `critical-unit`, `critical-integration` and `critical-e2e` suites at the end of `scripts/test-groups.conf` (a package, a file pattern, or for end-to-end tests a test-name pattern). `scripts/go-test-group.sh check critical-unit` (or `critical-integration`, `critical-e2e`) fails when a row matches no test or two rows claim one test.
- Web unit tests: the `include` list in `web/vitest.critical.config.ts`.
- The browser test (`make web-e2e`) and the high-availability, smoke and Compose checks are not critical.

List a test when it guards data loss, a wrong deploy target, sign-in or permissions, a migration, run or approval state, or the main deploy path. Everything else stays full-only.

## CI

The GitHub Actions workflow `.github/workflows/ci.yml` runs on every pull request and every push to `main`, with the critical tests only:

| Job | Runs |
| --- | --- |
| `lint` | `make lint` (every build tag, so full-only test files are still linted) |
| `test` | `make test-critical` |
| `integration` | `make test-integration-critical` (groups `api-store` and `engine-services`) and `make test-e2e-critical` |
| `terraform` | `make tf-check` |
| `web` | `make web-install web-lint web-test-critical web-build` |

`.github/workflows/full.yml` runs everything: `make test`, every integration group, `make test-e2e`, the high-availability chaos test, `make smoke`, `make compose-check`, `make web-test` and `make web-e2e` (`aws-runs.spec.ts` is skipped). Start it from the Actions tab (Run workflow); it also runs nightly.

The server workflow skips work that cannot be affected. A job named `changes` lists the changed files (the pull request's, or for a push to `main` the commits since the previous push) and decides with `scripts/ci-changed-code.sh`:

- Only docs, `LICENSE` and `deploy/terraform/` changed: the integration jobs are skipped. The how-to guides and `yaml-reference.md` in `Yumdrake Docs/` still count as code, because they are compiled into the web application.
- Only the CLI changed (`cli/`, `.github/workflows/cli.yml`, `.github/workflows/cli-release.yml`): everything except `changes` is skipped, because the CLI has its own workflow.
- The `Makefile`, `.golangci.yml` and the scripts are shared, so a change to them runs everything.
- If the changed files cannot be worked out (a new branch, a forced push), everything runs.

`ci-ok` is the check to require. It is green when every job passed or was skipped. `scripts/ci-changed-code.test.sh` tests the path rules; run it after you change them.

The CLI has its own workflow, `.github/workflows/cli.yml`. It runs only when `cli/`, the workflow, the `Makefile` or `.golangci.yml` change:

| Job | Runs |
| --- | --- |
| `lint` | `make -C cli lint` and `shellcheck` on `cli/install.sh` |
| `test` | `make -C cli test` and `cli/install_test.sh` |
| `build` | `make -C cli dist`, runs the Linux binary, and on pull requests uploads the archives as the `yumdrake-cli-dist` artifact |
| `cli-ok` | Green when the three jobs passed. It does not exist on pull requests that leave the CLI alone, so do not require it; require `ci-ok`. |

The `floci` workflow runs `make test-floci` on pull requests that touch a package with Floci tests (`internal/steps`, `internal/workspace`, `internal/awsx`, `internal/artifacts`, `internal/auditstream`, `internal/running`, `internal/secrets`, `internal/versions`, `cmd/yumdrake-demo`), `test/awstest`, a Floci test file, `go.mod` or `go.sum` (the AWS SDK versions), and nightly on main. It can also be started by hand (`workflow_dispatch`). It is not part of the required `ci-ok` check. The other Floci runs are local QA tests, run on a maintainer's machine when a maintainer asks for a QA pass: `make test-e2e` with `YUMDRAKE_TEST_AWS_ENDPOINT=http://localhost:4577`, `make web-e2e` with `YUMDRAKE_E2E_AWS_ENDPOINT=http://localhost:4577`, and `make demo-check`.

Two release workflows publish on tags:

- `.github/workflows/release.yml` builds and publishes the two images to `ghcr.io` for `linux/amd64` and `linux/arm64` when a tag starting with `v` is pushed.
- `.github/workflows/cli-release.yml` runs when a tag starting with `cli-v` is pushed, for example `cli-v0.1.0`. It tests the CLI, builds the four archives with the version from the tag (`v0.1.0`), and creates the GitHub release "yumdrake CLI v0.1.0" with the archives and `checksums.txt`. `cli-v0.1.0` does not match `v*`, so the two never run for each other. Running it again for the same tag updates that release. `cli/install.sh` installs from these releases; see `cli/README.md`.

## Commits and pull requests

- Use conventional commits: `feat:`, `fix:`, `chore:`, `docs:`, `refactor:`, with an optional scope, for example `fix(terraform): ...`.
- Say **why** in the message body, not only what changed.
- Keep a pull request to one subject. Describe what changed and how you checked it, and name any check you could not run.
- Open the pull request against `main`. Do not commit secrets, `.env` files or Terraform state.
- Run `make lint` and the tests that cover your change before you push. For Terraform changes, run `terraform fmt` and `make tf-check`. Plans and applies are never part of a change here.
- Keep documentation in step with the code: if you add a setting, a route, a command or a YAML field, update [Configuration](configuration.md), the [API reference](api-reference.md), the [CLI reference](cli-reference.md) or the [YAML reference](yaml-reference.md) in the same pull request.

Names are descriptive, and comments explain only what is not obvious from the code.
