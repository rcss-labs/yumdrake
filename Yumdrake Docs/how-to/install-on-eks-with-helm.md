# Install on EKS with Helm

This guide installs Yumdrake on an Amazon EKS cluster with the Helm chart in `deploy/helm/yumdrake`. The database and the cache are outside the cluster: PostgreSQL (for example RDS) and Valkey (for example ElastiCache). The chart creates the Deployments, Services, the migrate Job and the ServiceAccounts. It creates no Secrets: you create them first.

The chart's settings are in `deploy/helm/yumdrake/values.yaml`. That file is the list of every value, Secret name and Secret key. The [Installation](../installation.md) page lists the other setups.

## What you need

- An EKS cluster, with `kubectl` and Helm 3 on your machine.
- An RDS PostgreSQL database, with an owner user (`yumdrake` by default) and a database.
- An ElastiCache Valkey cluster, with two ACL users: one for the orchestrator and one for the runners. The ACL rules are in [Valkey users](../operations.md#valkey-users).
- The images `<registry>/yumdrake-orchestrator:<tag>` and `<registry>/yumdrake-runner:<tag>`, and `<registry>/yumdrake-assistant:<tag>` if you turn on the assistant. The default registry is `ghcr.io/rcss-labs`.
- An S3 bucket for config copies (`runner.artifacts.bucket`).
- A DNS name for the public address, and an ACM certificate for it if the load balancer terminates TLS.

## 1. Create the namespace and the four Secrets

The migrate Job runs before anything else in the release, and it needs its Secret. Create the namespace first, because `helm install --create-namespace` creates it too late for the Secrets.

```sh
kubectl create namespace yumdrake
```

Create four Secrets in the namespace. Each one holds only the keys its service may read. The names below are the defaults; if you change `existingSecret` in values, use your names.

| Secret | Keys |
| --- | --- |
| `yumdrake-orchestrator` | `PGPASSWORD`, `YUMDRAKE_VALKEY_PASSWORD`; with `secrets.mode` `local`: `YUMDRAKE_LOCAL_SECRET_KEY`, `YUMDRAKE_LOCAL_SHARED_SECRET_KEY`, `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY`; with the assistant on: `YUMDRAKE_ASSISTANT_SHARED_KEY`; optional: `YUMDRAKE_METRICS_TOKEN` |
| `yumdrake-runner` | `PGPASSWORD`, `YUMDRAKE_VALKEY_PASSWORD`; with `secrets.mode` `local`: `YUMDRAKE_LOCAL_SHARED_SECRET_KEY`, `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY` |
| `yumdrake-migrate` | `PGPASSWORD` (the owner's password), `YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD`, `YUMDRAKE_RUNNER_DATABASE_PASSWORD`; with `local`: `YUMDRAKE_LOCAL_SECRET_KEY`, `YUMDRAKE_LOCAL_SHARED_SECRET_KEY`, `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY`; with the assistant on: `YUMDRAKE_ASSISTANT_DATABASE_PASSWORD` |
| `yumdrake-assistant` | `PGPASSWORD`, `YUMDRAKE_ASSISTANT_SHARED_KEY`; optional: `YUMDRAKE_ASSISTANT_ANTHROPIC_API_KEY`, `YUMDRAKE_ASSISTANT_OPENAI_API_KEY`, `YUMDRAKE_ASSISTANT_GEMINI_API_KEY` |

The same value must appear in two Secrets:

- `PGPASSWORD` in `yumdrake-orchestrator` is the same as `YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD` in `yumdrake-migrate`.
- `PGPASSWORD` in `yumdrake-runner` is the same as `YUMDRAKE_RUNNER_DATABASE_PASSWORD` in `yumdrake-migrate`.
- `PGPASSWORD` in `yumdrake-assistant` is the same as `YUMDRAKE_ASSISTANT_DATABASE_PASSWORD` in `yumdrake-migrate`.
- `YUMDRAKE_ASSISTANT_SHARED_KEY` is the same in `yumdrake-orchestrator` and `yumdrake-assistant`.
- `YUMDRAKE_LOCAL_SHARED_SECRET_KEY` is the same in the orchestrator, runner and migrate Secrets.

Use a different generated value for each key. Generate the database passwords with `openssl rand -hex 24` and the `YUMDRAKE_LOCAL_*` keys with `openssl rand -base64 32`. The public key `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY` comes from the runner image: see [Local secret keys](../operations.md#local-secret-keys). With `secrets.mode: kms`, the `YUMDRAKE_LOCAL_*` keys are not needed and the chart needs `secrets.kmsKeyId`.

Example, with placeholders only:

```sh
kubectl create secret generic yumdrake-orchestrator -n yumdrake \
  --from-literal=PGPASSWORD='<orchestrator-db-password>' \
  --from-literal=YUMDRAKE_VALKEY_PASSWORD='<orchestrator-valkey-password>'
```

`--from-literal` puts the value in your shell history and in the process list while the command runs. On a shared machine, use `--from-env-file` with a file that you delete afterwards.

Repeat the command for the other three Secrets, with the keys from the table.

## 2. Set up the IAM roles (IRSA)

Each component has its own ServiceAccount, and each ServiceAccount can carry an IAM role through IAM roles for service accounts (IRSA). You create the roles yourself. The chart only sets the annotation `eks.amazonaws.com/role-arn` from these values:

- `orchestrator.serviceAccount.roleArn`
- `runner.serviceAccount.roleArn`
- `assistant.serviceAccount.roleArn`

Leave a value empty when the component needs no AWS access of its own.

What each role needs. The Terraform example, in `deploy/terraform/example/iam.tf`, has the same grants for its task roles. The list below only summarizes them.

- **Orchestrator.** It may assume the discovery roles of the accounts it reads, and nothing else. It reads and writes objects in the log archive bucket (`orchestrator.logBucket`) and lists it. It uses KMS keys for its secrets purposes when `secrets.mode` is `kms`. It reads the secrets of job webhooks when those are used, and deletes the workspace files of finished runs when `workspaceBucket` is set.
- **Runner.** It may assume the deployment roles of the accounts it deploys to, and nothing else. It reads and writes the artifact bucket (`runner.artifacts.bucket`). It reads and writes the workspace bucket when `workspaceBucket` is set. It uses KMS keys through S3 when `secrets.mode` is `kms`. For `run-code`, it starts tasks in the named ECS cluster and reads their logs.
- **Assistant.** It calls the Bedrock models that you enable, in the deployment's region only. When the provider keys are in its Kubernetes Secret (`YUMDRAKE_ASSISTANT_*_API_KEY`), the role needs no Secrets Manager access. When you name provider keys in **Admin > Assistant** instead, they are read from Secrets Manager, and the role needs `secretsmanager:GetSecretValue` on the secrets under `YUMDRAKE_ASSISTANT_SECRETS_PREFIX` (default `yumdrake/assistant/`) and nothing else.

Give each role a trust policy for the cluster's OIDC provider and for the one ServiceAccount of the component. Do not share one role between components.

## 3. Write the values file

Create a file, for example `values.yaml`, that holds the settings of your installation. Replace every placeholder. Do not put a secret value in it.

```yaml
env: prod
owner: platform-team
image:
  tag: v1.2.3
publicURL: https://yumdrake.example.com
trustedProxies: <load-balancer-subnet-cidr-1>,<load-balancer-subnet-cidr-2>
database:
  host: <rds-endpoint>
valkey:
  addr: <valkey-endpoint>:6379
  tls: true
orchestrator:
  serviceAccount:
    roleArn: arn:aws:iam::<account-id>:role/<orchestrator-role>
runner:
  artifacts:
    bucket: <config-copies-bucket>
  serviceAccount:
    roleArn: arn:aws:iam::<account-id>:role/<runner-role>
```

The required values are:

- `env` and `owner`: they are written as labels on every resource.
- `image.tag`: an exact release tag such as `v1.2.3`. The value `latest` is refused.
- `publicURL`: the address people open, with `https://`.
- `database.host`: the PostgreSQL host.
- `valkey.addr`: Valkey as `host:port`.
- `runner.artifacts.bucket`: required unless `runner.artifacts.store` is `emptyDir`. That setting is for tests only, because its files are lost with the pod.

The chart refuses to render when one of these is empty, and the error names the value.

Other settings:

- `trustedProxies` is set in step 5 (item 3).
- `valkey.tls` must be `true` for ElastiCache with encryption in transit.
- `database.sslmode` is `require` by default. The database URLs carry no password; each component reads its password from `PGPASSWORD`.
- `orchestrator.logBucket` archives run logs to S3. Empty keeps them in PostgreSQL.
- `workspaceBucket` is the bucket where runs keep the files that steps pass to each other. Empty turns it off.
- `metrics.outputs` is `prometheus` by default; see step 7.
- `extraEnv` on each component takes the settings that have no value in the file. Each entry is a Kubernetes `EnvVar`, and a secret goes through `valueFrom`:

  ```yaml
  orchestrator:
    extraEnv:
      - name: <SETTING_NAME>
        value: "<value>"
  ```

  The chart refuses an `extraEnv` entry that gives a secret as an inline `value` (a name with `PASSWORD`, `SECRET`, `TOKEN`, `SHARED_KEY`, `API_KEY` or `PUBLIC_KEY` in it), and an entry whose name the chart already sets from a Secret, such as `PGPASSWORD`. Use `valueFrom.secretKeyRef` for a new secret setting.
- Secrets for jobs. `YUMDRAKE_SECRETS_ACCOUNT` (the 12-digit id of Yumdrake's own AWS account) and, if you changed it, `YUMDRAKE_SECRETS_PREFIX` are not chart values. Set both through `extraEnv` on the orchestrator and on the runner, with the same values on both, as the ECS example does. Without the account, no secret reference can be created and a step that uses secrets fails its plan. See [Manage secrets](manage-secrets.md) and [Configuration](../configuration.md#orchestrator).

The names of the settings and what they mean are in [Configuration](../configuration.md#orchestrator), [Runner](../configuration.md#runner) and [Settings both services read](../configuration.md#settings-both-services-read).

## 4. Install

```sh
helm install yumdrake deploy/helm/yumdrake -n yumdrake -f values.yaml --wait --timeout 15m
```

Run the command from the root of the repository, or change the path to the chart. `--wait` returns when the Deployments are ready. `--timeout 15m` is there because Helm also waits for the migrate hook Job, whose `activeDeadlineSeconds` is 600 (10 minutes), and the default Helm timeout of 5 minutes would end a slow migration early. If it fails, check the pods with `kubectl get pods -n yumdrake` and the Job with `kubectl logs job/<migrate-job-name> -n yumdrake`.

Every resource has the labels `app: yumdrake`, `env` and `owner`, and every container has CPU and memory requests and limits from values. Pods do not mount a ServiceAccount token, because IRSA does not need one.

## The migrate Job

The migrate Job is a `pre-install,pre-upgrade` Helm hook. It runs `yumdrake-orchestrator migrate` as the database owner. It applies the schema migrations and sets the passwords of the service roles (`yumdrake_orchestrator`, `yumdrake_runner`, and `yumdrake_assistant` when the assistant is on). See [Database roles](../operations.md#database-roles).

The orchestrator never migrates when it starts: the chart sets `YUMDRAKE_MIGRATE_ON_START=false`. The services start only after the Job has finished.

The Job runs before the chart's own ServiceAccounts exist. If it needs a ServiceAccount, give it an existing one with `migrate.serviceAccountName`. Create that ServiceAccount yourself first. If you leave it empty, the Job uses the namespace's default ServiceAccount, and the chart does not annotate any role for it. Set `migrate.enabled` to `false` only if you run the migration some other way.

## 5. Reach the orchestrator

The chart does not create an Ingress. The orchestrator Service is `ClusterIP` on port 80, and it has the port named `http`. Expose it with an Ingress of your own. The AWS Load Balancer Controller is one way.

1. The Service is `<release>-yumdrake-orchestrator`, or `yumdrake-orchestrator` when the release name already contains `yumdrake` (as in the install command above). `kubectl get svc -n yumdrake` lists it.
2. Create an Ingress for that Service on port 80, with your host name and certificate. For an internet-facing ALB, these annotations are common:

   ```yaml
   metadata:
     annotations:
       alb.ingress.kubernetes.io/scheme: internet-facing
       alb.ingress.kubernetes.io/target-type: ip
       alb.ingress.kubernetes.io/certificate-arn: <acm-certificate-arn>
       alb.ingress.kubernetes.io/load-balancer-attributes: idle_timeout.timeout_seconds=300
   ```

   The idle timeout of 300 seconds keeps the live event stream open between events.
3. Set `trustedProxies` in the values file to the CIDRs of the load balancer's subnets, and run `helm upgrade` (step 8). The sign-in limits then count the real client. See [Behind a proxy](../operations.md#behind-a-proxy).
4. Point the DNS name at the load balancer.

The probes of each component use these ports:

| Component | Port | Startup, liveness and readiness |
| --- | --- | --- |
| Orchestrator | `http`, 8080 | `/healthz` for startup and liveness, `/readyz` for readiness |
| Runner | `health`, 8081 | the same paths on that port |
| Assistant | `http`, 8090 | the same paths on that port |

## 6. Create the first admin

Run the command from [Installation](../installation.md#4-create-the-first-admin) in an orchestrator pod:

```sh
kubectl exec -it deploy/<orchestrator-deployment> -n yumdrake -- /yumdrake-orchestrator create-admin --email <email> --name "<name>"
```

Give the password on standard input, as the Compose page describes. Keep this account as the break-glass admin; see [Security](../security.md#the-break-glass-account).

## 7. Scrape the metrics

With `metrics.outputs` containing `prometheus` (the default), the orchestrator serves `/metrics` on port 9464. The chart puts that port on its own `ClusterIP` Service, `<release>-yumdrake-orchestrator-metrics` (`yumdrake-orchestrator-metrics` in the install above), with a port named `metrics`. The main orchestrator Service has no metrics port, so an Ingress or a load balancer on it never reaches `/metrics`. Point Prometheus at the metrics Service; if you run the Prometheus Operator, a ServiceMonitor on it does the same.

If you set `YUMDRAKE_METRICS_TOKEN` in the orchestrator's Secret, `/metrics` asks for a bearer token, so the scraper must send it. The token is optional: without it, `/metrics` is open to every pod that can reach the metrics Service inside the cluster, so use a NetworkPolicy to limit who can. When a ServiceMonitor scrapes every pod, aggregate with `max without (instance)`: the replicas report the same cluster-wide values, and `sum` would multiply them by the number of replicas (see [Monitoring and metrics](../operations.md#monitoring-and-metrics)). With `metrics.outputs` set to `[]`, the chart opens no metrics port. What the outputs contain is described in [Monitoring and metrics](../operations.md#monitoring-and-metrics).

## 8. Upgrade

Change `image.tag` in the values file to the new release, then run:

```sh
helm upgrade yumdrake deploy/helm/yumdrake -n yumdrake -f values.yaml --wait --timeout 15m
```

The migrate Job runs first, as a `pre-upgrade` hook, and the new pods start only after it succeeds. The `--timeout 15m` is the same as for the install: Helm waits for the Job. Back up the database before an upgrade, as the backup section of [Operations](../operations.md) describes. Read the upgrade notes in [Upgrades](../operations.md#upgrades) for the release you move to.

## 9. Turn on the assistant

The assistant is off by default. To turn it on:

1. Set `assistant.enabled: true` in the values file.
2. Set `YUMDRAKE_ASSISTANT_SHARED_KEY` in `yumdrake-orchestrator` and in `yumdrake-assistant`, with the same value.
3. Set `YUMDRAKE_ASSISTANT_DATABASE_PASSWORD` in `yumdrake-migrate`, and set `PGPASSWORD` in `yumdrake-assistant` to the same value.
4. Set `assistant.serviceAccount.roleArn` when the assistant calls Bedrock, and give that role the model permissions described in step 2.
5. Run `helm upgrade` as in step 8. The migrate Job creates the assistant's database role.

Then follow [Turn on the assistant](turn-on-the-assistant.md) to set the provider and models in **Admin > Assistant**, and to grant the people who may use it.
