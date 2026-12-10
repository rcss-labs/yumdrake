# Quick start

Two ways to start: run the bundled demo to see Yumdrake work in a few minutes, or set it up for real on one host with Docker Compose.

## Try the demo

The demo runs the real deployment steps against a local AWS emulator (Floci) that it starts itself. Nothing real is touched, and the demo refuses to run anywhere except on `localhost`.

You need Docker with Compose v2.24 or newer and a clone of the repository.

```sh
git clone https://github.com/rcss-labs/yumdrake.git
cd yumdrake
make demo
```

The first build takes a few minutes. When it finishes, open <http://localhost:18280> and sign in as one of these:

| Person | Email | Password | May |
| --- | --- | --- | --- |
| Admin | `admin@demo.yumdrake.test` | `demo-admin-password` | Everything |
| Deployer | `deployer@demo.yumdrake.test` | `demo-deployer-password` | Plan, run, cancel and restore in `dev` and `qa`, approve `prod`, read logs |
| Viewer | `viewer@demo.yumdrake.test` | `demo-viewer-password` | Look only |

The demo has three environments (`dev` and `qa` in one AWS account, `prod` in another), three ECS services (`web`, `api`, `worker`), a website (`site`, which is not an ECS service) and eight jobs. In the folder Backend are "Deploy the whole platform" and "Deploy the API" (which also checks the API is healthy afterwards). In the folder Frontend are "Deploy the web frontend", "Deploy the site" and "Clear the site cache". In the folder Operations are "Restart services", "Stop services" and "Start services". In the local AWS every ECS service runs version 1.4.1. Images for 1.4.2 exist, and so does a 1.4.3 of `api` whose container exits at once, so you can watch both a deployment that succeeds and one that fails.

### A first deployment

1. Open the job "Deploy the whole platform" from **Jobs**.
2. Choose an environment such as `dev`, pick version 1.4.2 in the version picker, and select **Run**.
3. The run starts by itself. Read the plan on the run page: the version change of each service, the config changes (key names only) and the checks.

To see a failure, use **Choose services** and set `api` to 1.4.3. The run ends **Failed** (the page says how many services were updated), "What failed" names the `api` and its exit code, and **Restore** puts the other services back.

### Deploy the site

"Deploy the site" in the folder Frontend builds a small website and publishes it. Open it, choose `qa`, and pick a version in the version picker: the picker lists the folders of a build bucket (`2.0.0`, `2.1.0` and `2.2.0`), not image tags. Select **Run**. The plan shows each step in words: the zip and the config file it will read, the container the build runs in, where the page will be published and which paths of the distribution will be cleared. The run then:

1. gets the zip of the version and the config file of the environment from the build bucket (`s3-action`);
2. runs the build in a real one-off container, which unpacks the zip, writes the environment's text and the version into the page, and stops if fewer than three files come out (`run-code`);
3. publishes the result to the `qa` site bucket, saving the files it replaces first (`s3-publish`);
4. invalidates the site's distribution (`cf-invalidation`);
5. asks the published page for its text (`verify` with a `url`).

Run it again with another version and the page changes: it shows the version and the environment's own banner. "Clear the site cache" is only the invalidation. The `prod` environment needs a second person to approve. The build needs a container image: the first run downloads `curlimages/curl` into the local AWS's Docker, which needs internet access once.

### Stop and start services

Open "Stop services" in the folder Operations, choose `qa`, and tick only `worker`. There is no version picker, because stopping a service deploys no version. When the run has succeeded, the `worker` service runs no task. Run "Start services" for `worker` in `qa` to bring it back. See [Stop and start services](how-to/stop-and-start-services.md).

### The same thing from the command line

```sh
make build                      # builds bin/yumdrake and the rest (needs Node once: make web-install)
export YUMDRAKE_SERVER=http://localhost:18280
bin/yumdrake login
bin/yumdrake run deploy-all --env dev --set all=1.4.2 --watch
```

`yumdrake login` prints a short code and opens your browser so you can confirm it. See the [CLI reference](cli-reference.md).

### Stop the demo

```sh
make demo-down    # stops it and deletes its data
```

## Set it up for real with Docker Compose

This takes you from nothing to a first deployment on one host that has only Docker. [Installation](installation.md) has the full detail.

You need a DNS name pointing at the host, ports 80 and 443 reachable, Docker with Compose v2.24 or newer, and `openssl`.

### 1. Get the files

```sh
git clone --branch <release-tag> https://github.com/rcss-labs/yumdrake.git
cd yumdrake/deploy/compose
```

Use the release tag you want to run, for example `v1.0.0`. The images are published to `ghcr.io/rcss-labs` for each version tag.

### 2. Fill in `.env`

```sh
cp .env.example .env
chmod 600 .env
```

Replace every `<placeholder>`. Generate the secrets like this:

```sh
openssl rand -hex 24      # YUMDRAKE_DATABASE_PASSWORD, and again, each time a new value, for the other four passwords in .env (two database roles, two Valkey users)
openssl rand -base64 32   # YUMDRAKE_LOCAL_SECRET_KEY, and again, different, for YUMDRAKE_LOCAL_SHARED_SECRET_KEY and YUMDRAKE_LOCAL_RUNNER_SECRET_KEY
```

Then print the public key for the runner key and put it in `.env` as `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY`: `docker run --rm -e YUMDRAKE_LOCAL_RUNNER_SECRET_KEY=<the runner key> ghcr.io/rcss-labs/yumdrake-runner:<tag> local-deploy-public-key`.

Set `YUMDRAKE_VERSION` to the release tag, `YUMDRAKE_PUBLIC_HOST` to the DNS name, and `YUMDRAKE_PUBLIC_URL` to `https://` plus the same name. Keep a copy of the three secret keys outside the host: without it, stored connections and archives cannot be read.

### 3. Start

```sh
docker compose up -d --wait
docker compose ps
```

Every service should be `healthy`. Caddy fetches a certificate on first start, which can take a minute.

### 4. Create the first admin

```sh
read -rp "Email: " ADMIN_EMAIL
read -rp "Name: " ADMIN_NAME
read -rs -p "Password: " ADMIN_PASSWORD; echo
printf '%s\n' "$ADMIN_PASSWORD" | docker compose exec -T orchestrator \
  /yumdrake-orchestrator create-admin --email "$ADMIN_EMAIL" --name "$ADMIN_NAME"
unset ADMIN_PASSWORD
```

The password must be at least 12 characters. The command prints `created`.

### 5. Connect AWS, GitHub and your YAML

Sign in at your public URL, then open **Admin**:

1. **AWS accounts**: connect each account that holds ECS services. See [Connect an AWS account](how-to/connect-an-aws-account.md).
2. **GitHub**: add a token or a GitHub App for the owner of your config repositories. See [Connect GitHub](how-to/connect-github.md).
3. **Git sources**: set the inventory source (repository, branch and path of the folder that holds `accounts.yaml` and `services/`). See the [YAML reference](yaml-reference.md).
4. On the **Jobs** page, register a job file. Its `folder:` line decides where it appears.

Check your YAML before you push it:

```sh
yumdrake-validate ./inventory --job ./jobs/deploy-backend.yaml
```

### 6. Deploy

Open the job, choose an environment and versions, plan, read the plan and start. [Deploy from the web](how-to/deploy-from-the-web.md) walks through it.
