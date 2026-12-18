# Check images with Snyk

[Snyk](https://snyk.io) tests container images for vulnerabilities. Yumdrake can read those results before an image is promoted or deployed. Two things use them: the `snyk` source of an `ecr-promote` scan, and the `snyk-check` step, which checks one image on its own.

Both use the same gate as the ECR scan of `ecr-promote`. Snyk does not replace ECR's findings. It adds to them.

You need the `manage_connections` permission to add a connection, and `manage_jobs` to register the job.

## Add a connection

There is one Snyk connection for the whole installation.

1. Open **Admin, Snyk**.
2. Choose the **region**: `US` (api.snyk.io), `EU` (api.eu.snyk.io) or `AU` (api.au.snyk.io).
3. Enter the **organization ID**. It is a UUID.
4. Enter the **API token** of a read-only service account. The account needs to view the organization, its projects, the project snapshots and the container images.
5. Save, then choose **Test**. It reads the organization and shows its name.

The token is stored encrypted. It is never shown again after you save it; only its last four characters are shown, and only for a token of 12 characters or more. An empty token field on edit keeps the stored token. Changing the region needs the token to be entered again. Every change to the connection is in the audit log.

## Check the findings of a promote

`scan.sources` decides which scans the `ecr-promote` gate reads. The default is `[ecr]`, so an existing job is unchanged. To also read Snyk's findings:

```yaml
    scan: {sources: [ecr, snyk], fail_on: critical, approve_on: high, approve: {groups: [security]}}
```

- `sources` is a list of `ecr` and `snyk`, at least one, with no duplicates.
- Naming `snyk` without a Snyk connection is a plan error.
- The findings of every source go through the same gate. The worst finding of any source decides.
- The plan and the run page show each finding with its source.

The other `scan` fields work as they do for ECR. See [Stop images with vulnerabilities](promote-an-image.md#stop-images-with-vulnerabilities).

## Check one image with snyk-check

`snyk-check` checks an ECR image in Snyk. It copies nothing and changes nothing. It is useful when the image is built and tested somewhere else, and you only want the gate:

```yaml
- name: snyk
  use: snyk-check
  group: backends
  image: "111122223333.dkr.ecr.eu-central-1.amazonaws.com/apps/api:{version}"
  fail_on: critical
  approve_on: high
  approve: {groups: [security]}
```

- `group` names the group of services the step belongs to. The step runs once per service of the group, so the image usually names `{service}`, or the group has one service.
- `image` is an ECR image URI, followed by `:<tag>` or `@sha256:<digest>`. Placeholders work, such as `{version}`. The registry host ends in `.amazonaws.com`, or `.amazonaws.com.cn` in the China regions.
- `fail_on`, `approve_on`, `approve`, `required`, `wait` and `allow_unscanned` are the same as the `scan` fields of `ecr-promote`. Give at least one of `fail_on` or `approve_on`.
- `repo` and `branch` are refused. Snyk's API does not say which commit an Open Source or Code project was tested at, so a repository cannot be checked against the commit being deployed. Check the image instead.
- `approve` names who may approve the findings. It is asked only when the findings reach `approve_on`.
- The step outputs `digest` (the image checked) and `verdict`: `pass`, or `approved` when it passed after an approval.
- Pass the `digest` output to the steps that come later (as `{steps.snyk.digest}`, where a field takes step outputs) and use that digest. The verdict applies to that digest only; a tag can move to another image after the check.

The full list of fields is in the [YAML reference](../yaml-reference.md#snyk-check).

## What Yumdrake matches

Yumdrake does not match by tag. It reads the manifest of the exact digest that is checked, and looks for a Snyk project snapshot of an image whose ID is the manifest's config digest. Snyk uses that config digest as the image ID.

- A new image is never approved by an old test. If Snyk has only tested an older image under the same tag, the image is not matched.
- For a multi-architecture image, every image in the list must have been tested by Snyk.
- If several projects hold a snapshot of the image, each one is read.

## When Snyk has not tested the image

If Snyk has not seen the image, the image counts as pending. The step waits for `wait` (default `10m`, from `1s` to `2h`) and then counts the image as unscanned. An unscanned image fails the step, unless `allow_unscanned` is `true`.

## What counts as a finding

- Only vulnerabilities count. Licence issues do not.
- Issues that are ignored in Snyk are not counted.
- Issues that are patched in Snyk are not counted.

Severity and the gate work as they do for ECR: a finding of `fail_on` severity or worse fails the step, and a finding of `approve_on` severity or worse asks for an approval first.

## What can go wrong

| Symptom | Cause |
| --- | --- |
| The plan says the scan names snyk, but no Snyk connection is set up | Add the connection under **Admin, Snyk**. |
| The test on **Admin, Snyk** fails with a bad token or organization | Check the organization ID is the UUID of your organization, and that the token is for a read-only service account that can view it. |
| The step says the image is unscanned | Snyk has not tested this exact image yet. Test it in Snyk, or set `allow_unscanned: true` if you accept that. |
| The step fails although a test of the same tag passed | The old test was of an earlier image. Snyk must test the image with this digest. |
| The file is refused with `repo` or `branch` on `snyk-check` | Remove them. `snyk-check` takes an `image` only. |

See also [Promote an image and deploy it](promote-an-image.md) and [Require approvals](require-approvals.md).
