# Mark deploys in CloudWatch and Coralogix

A marker is a line on your graphs that shows when a version went live. Yumdrake makes one for each deploy and each restore, and sends it to up to three places: a CloudWatch metric, a vertical annotation on the CloudWatch dashboards you name, and a version tag in Coralogix. Each place is optional.

You need a way to change the job file and the service file (a pull request), and access to the AWS account's CloudWatch dashboards if you want annotations.

## What a marker is

A marker is made when a run finishes in state `succeeded`, `partially_succeeded` or `failed`. It is made for each service the run deployed with a step that changes a version (`copy-config`, `ecs-deploy`, `lambda-deploy`, `s3-publish` or `ecr-promote`), and for every service a restore updated. A job that only scales, restarts or checks makes no marker. A service that failed in the run gets no marker, because it changed nothing for sure. A run that needs reconciliation gets its markers when it reaches its final state.

A restore gets its own marker. It uses the metric `Restores` instead of `Deployments`, an orange annotation (`#ff7f0e`) instead of a green one (`#2ca02c`), and a title that starts with `Restore`.

Every marker has the same title, which links to the run:

```
Deploy api 1.4.2 · run 45 · https://yumdrake.example.com/runs/45
```

Markers go through the same outbox as Slack messages. A marker that fails is tried again: up to 12 attempts, with waits that grow up to 15 minutes, and it is given up after 24 hours at most. A failed marker never fails the run and never changes its state. Each failure is written to the orchestrator log as `marker failed` with a short code. See [Troubleshooting](#troubleshooting).

## The CloudWatch metric

With `emf` in `YUMDRAKE_METRICS`, each marker writes one line in the CloudWatch embedded metric format. See [Monitoring and metrics](../operations.md#monitoring-and-metrics).

- Namespace: `Yumdrake`.
- Metrics: `Deployments` and `Restores`, with value 1 and unit `Count`.
- Dimensions: `Service` and `Environment`, plus the ones in `YUMDRAKE_METRICS_DIMENSIONS`.
- Properties: `RunURL`, `Version` and `Job`. Properties are not dimensions, so they do not split the metric. You can search them in Logs Insights.

To show the markers on a graph, open the widget, add the metric `Deployments` (or `Restores`) from the namespace `Yumdrake`, and choose the `Service` and `Environment` you want. Set the statistic to `Sum` and the period to 1 minute, and put the metric on the right axis. A deploy then shows as a spike of 1 at the time of the deploy.

## Dashboard annotations

Yumdrake can put a vertical annotation on CloudWatch dashboards at each deploy and restore of a service. You name the dashboards in the service file, in the environment they belong to:

```yaml
environments:
  prod:
    ecs_service: ...
    cloudwatch_dashboards: [api-prod, checkout-overview]
```

The rules:

- One to 10 names. Each is letters, digits, `-` and `_`, at most 255 characters, and no name is repeated.
- The dashboards must be in the environment's own AWS account.
- Yumdrake reads and writes the dashboards with the account's discovery role. The operator grants that role `cloudwatch:GetDashboard` and `cloudwatch:PutDashboard` on each dashboard you name, for example:

```json
{
  "Effect": "Allow",
  "Action": ["cloudwatch:GetDashboard", "cloudwatch:PutDashboard"],
  "Resource": [
    "arn:aws:cloudwatch::222222222222:dashboard/api-prod",
    "arn:aws:cloudwatch::222222222222:dashboard/checkout-overview"
  ]
}
```

What changes in a dashboard:

- Each time-series metric widget gets one vertical annotation. Its label starts with `[yumdrake] `, followed by the marker's title.
- Only annotations whose label starts with `[yumdrake] ` are Yumdrake's. Everything else in the dashboard is kept.
- A widget keeps at most 20 of Yumdrake's annotations. The oldest are removed first.
- If someone saves the dashboard at the same moment, the change is lost, Yumdrake sees that and tries the marker again.
- The check after Yumdrake's save protects only Yumdrake's own write. If a person saves the dashboard from the console at the same moment, one of the two edits can overwrite the other.

## Coralogix version tags

Yumdrake can add a version tag to Coralogix for each marker. Add a `coralogix` block under `notify` in the job file:

```yaml
notify:
  coralogix:
    region: eu2
    secret: coralogix_api_key
    application: shop   # optional; the run's environment when left out
```

- `region` is one of `us1`, `us2`, `us3`, `eu1`, `eu2`, `ap1`, `ap2` or `ap3`. Yumdrake calls `api.<region>.coralogix.com`.
- `application` is optional. Left out, the tag uses the run's environment.
- `notify` may hold only `coralogix`. No Slack channel or webhook is needed. `notify.on` does not filter markers.

The key:

1. In Coralogix, create a personal or team API key with the `CICDIntegration` preset.
2. Store the key in AWS Secrets Manager under the prefix Yumdrake may read (see [Manage secrets](manage-secrets.md)).
3. Add it in **Admin, Secrets** with a name, for example `coralogix_api_key`.
4. Name it in `notify.coralogix.secret`.

A run is refused when the named secret is not defined. Yumdrake never logs or stores the key.

Each tag has these fields:

- `name`: the marker's title.
- `application`: the `application` of the job, or the run's environment.
- `subsystem`: the service's name.
- `timestamp`: when the run finished, in epoch milliseconds.

## Troubleshooting

Each failed marker is written to the orchestrator log as `marker failed` with one of these codes. The run is not affected.

- `dashboard not found`: no dashboard with that name exists in the environment's account. Check the name in the service file and the account.
- `access denied`: the discovery role may not read or write the dashboard. Check the IAM statement in [Dashboard annotations](#dashboard-annotations).
- `HTTP 401` or `HTTP 403`: Coralogix refused the key. Check that the key is still valid and has the `CICDIntegration` preset.
- `could not read the API key`: Yumdrake could not read the secret named in `notify.coralogix.secret`. Check that it is defined in **Admin, Secrets**.
- `changed by someone else`: someone saved the dashboard while Yumdrake was writing it. Yumdrake tries again on its own, so no action is needed unless the marker is given up.
- `dashboard refused the change`: CloudWatch refused the dashboard body Yumdrake wrote. The marker is given up at once; it is not tried again.
- `could not reach CloudWatch`: the sign-in or one of the three CloudWatch calls failed or timed out (25 seconds for one marker). Yumdrake tries again.
- `could not reach Coralogix`: the connection to the region's API failed or timed out (10 seconds). Yumdrake tries again.
- `could not write the metric`: the metric line could not be written to standard output. Yumdrake tries again.
- `the metric is not valid`: the metric rules refused the line, for example a dimension in `YUMDRAKE_METRICS_DIMENSIONS` named `RunURL`, or an empty environment. The marker is given up at once.
- `no sink for the target`: this orchestrator has no sender for the marker's kind. Check that every orchestrator runs the same release.
- `not delivered in time`: the marker was not sent within 24 hours, so it is given up.
- `HTTP <n>`: Coralogix answered with status `n` and refused the tag. `400`, `401`, `403`, `404` and `422` are given up at once. Every other status, including `429` and `5xx`, is tried again. A `3xx` redirect is also given up at once, because redirects are never followed, so asking again cannot help.
