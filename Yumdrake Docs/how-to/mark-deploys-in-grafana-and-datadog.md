# Mark deploys in Grafana and Datadog

Yumdrake can put a deploy on your Grafana or Datadog graphs. Grafana gets an annotation, and Datadog gets a change event. Each deploy and each restore makes one of them, the same way the CloudWatch and Coralogix markers are made. Set up one, both, or neither.

You need a way to change the job file (a pull request), and access to the Grafana or Datadog account where you can create a token or an API key.

The rules for which steps get a marker, how restores are marked, retries, and the fact that a failed marker never fails a run are the same as for the other markers. See [Mark deploys in CloudWatch and Coralogix](mark-deploys-in-cloudwatch-and-coralogix.md#what-a-marker-is).

## Grafana

### Set up the token

1. In Grafana, create a service account. Give it a role with the `annotations:create` permission: **Editor** on Grafana OSS, or the narrower **Annotation Writer** role on Grafana Enterprise and Grafana Cloud.
2. Create a token for the service account.
3. Store the token in **Admin, Secrets** with a name, for example `grafana_token`.

### Set up the job

Add a `grafana` block under `notify` in the job file:

```yaml
notify:
  grafana:
    url: https://grafana.example.com
    secret: grafana_token
    dashboard_uid: api-prod   # optional
```

- `url` is the address of your Grafana. It is `https`, with no query or fragment.
- `secret` is the name you gave the token in **Admin, Secrets**.
- `dashboard_uid` is optional. Use the UID of one dashboard if the annotations should belong to it.

### What the annotation holds

Each annotation has:

- `time`: when the run finished.
- `text`: the marker's title, such as `Deploy api 1.4.2 · run 45 · https://yumdrake.example.com/runs/45`.
- `tags`: `yumdrake`, `deploy` or `restore`, `service:<service>`, `env:<environment>`, and `version:<version>` when the version is known.

Without `dashboard_uid`, the annotation belongs to the whole organization, not to one dashboard. To show it, open a dashboard, add an annotation query, set **Filter by** to **Tags**, and enter the tags, for example `service:api` and `env:prod`. Every deploy of that service in that environment then shows on that dashboard.

A Grafana in a private network can be used, but its host name must be allowed by the operator in `YUMDRAKE_WEBHOOK_ALLOW`. The URL follows the same address rules as webhooks. See [Send run events to your own system](send-run-events-to-your-own-system.md).

## Datadog

### Set up the key

1. In Datadog, create an API key. You do not need an application key.
2. Store the key in **Admin, Secrets** with a name, for example `datadog_api_key`.

### Set up the job

Add a `datadog` block under `notify` in the job file:

```yaml
notify:
  datadog:
    site: datadoghq.eu
    secret: datadog_api_key
```

- `site` is the Datadog site of your account. It is one of `datadoghq.com`, `us3.datadoghq.com`, `us5.datadoghq.com`, `datadoghq.eu`, `ap1.datadoghq.com`, `ap2.datadoghq.com`, `uk1.datadoghq.com`, `ddog-gov.com` or `us2.ddog-gov.com`. For `datadoghq.eu`, the web application is at `app.datadoghq.eu`.
- `secret` is the name you gave the key in **Admin, Secrets**.

Yumdrake sends each marker to `https://event-management-intake.<site>/api/v2/events` as a change event. Each event has:

- `title`: the marker's title.
- `tags`: `service:<service>`, `env:<environment>`, `version:<version>` when the version is known, `yumdrake_kind:deploy` or `yumdrake_kind:restore`, `yumdrake_job:<job>`, and `yumdrake_run:<run>`.

To overlay the events on a dashboard, add the timeseries widget's **Event Overlays** and search for the tags, for example `tags:service:api env:prod`. You can search the same tags in the Event Explorer, or in Change Tracking on the service's page.

Datadog refuses an event that is more than 18 hours old. A marker that waited longer than that is given up.

## Both targets

- Grafana and Datadog are not filtered by `notify.on`. Every deploy and restore is marked.
- A missing secret refuses the run, as it does for Coralogix. Define the secret in **Admin, Secrets** first.
- Yumdrake never logs the token or key, and never puts it in an error.

## Troubleshooting

Each failed marker is written to the orchestrator log as `marker failed` with one of these codes. The run is not affected.

| Code | What it means |
| --- | --- |
| `bad marker` | The stored marker is missing the settings its sender needs. The marker is given up at once. |
| `could not read the token` | Yumdrake could not read the secret named in `notify.grafana.secret`. Check that it is defined in **Admin, Secrets**. |
| `could not read the API key` | Yumdrake could not read the secret named in `notify.datadog.secret`. Check that it is defined in **Admin, Secrets**. |
| `could not reach Grafana` | The connection to Grafana failed or timed out (retried), or the address is refused by the webhook address rules, for example a private network that the operator has not allowed in `YUMDRAKE_WEBHOOK_ALLOW` (given up at once). |
| `could not reach Datadog` | The connection to the Datadog intake failed or timed out. Yumdrake tries again. |
| `HTTP 401` or `HTTP 403` | The token or key is wrong, or the account lacks the permission. For Grafana, check the service account's role. For Datadog, check that the API key is still active. |
| `HTTP <n>` | The service answered with status `n` and refused the marker. `400`, `401`, `403`, `404`, `413`, `422` and redirects are given up at once, because asking again cannot help. Every other status, including `429` and `5xx`, is tried again. |
