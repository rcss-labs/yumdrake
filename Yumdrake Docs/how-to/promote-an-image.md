# Promote an image and deploy it

Production should run the image that was tested, not a rebuild. The `ecr-promote` step copies the image of the chosen version from the repository where it was built or tested into the service's repository in the run's environment, by digest. The `ecs-deploy` step after it then deploys exactly that image.

## What you need set up

- **The service has an `ecr_repository`** in the environment that receives the image.
- **Both AWS accounts are connected** (the environment's and, when different, the one that holds the image), and each has `enable_ecr_promote` and its repository list set: see [Access for ecr-promote](connect-an-aws-account.md#access-for-ecr-promote).
- **The image is tagged with the version** you will choose in the source repository.
- **The permission to run** the job in the environment.

## The job

```yaml
apiVersion: yumdrake/v1
kind: Job
name: promote-and-deploy
groups:
  backends:
    services: [api]
steps:
  - name: promote
    use: ecr-promote
    group: backends
    from: "apps/{service}"
    from_account: "{build_account}"
    tag: stable
  - name: deploy
    use: ecs-deploy
    group: backends
    needs: [promote]
```

`from_account` and `from_region` are optional (the environment's account and the destination's region). `build_account` is a var of the service in that environment, in quotes. `tag` is an extra tag put on the copied image too; leave it out if you do not need one. It is for a name that moves, such as `stable`, and must not be a version: `{version}` in it is refused, and so is a tag equal to the run's version.

## Plan and review

Plan the run with the version. The plan shows, for each service, the source and destination, the pinned digest (`sha256:...`), the size and whether it will be copied or is already there. The plan fails, and nothing is copied, when:

- the source has no image with that tag;
- the destination already has that version tag on a different image (`a version is never overwritten`): choose another version or fix the tag by hand;
- the service's repository is not in the environment's account (the step writes with that account's credentials);
- the image is larger than the runner's `YUMDRAKE_PROMOTE_MAX_BYTES`;
- a role lacks one of the ECR permissions, named in the failed check.

The deploy of the same service is checked against the promote's source, and uses the pinned digest, so the job plans although the destination does not have the image yet.

## Run it

Start the run. The log of the promote step tells how many layers were copied and how many the destination already had. Running it again after an interruption is harmless: finished layers are skipped, an image already there is accepted, and the version tag is read again right before the image is put. A cancel is seen before the next part of a layer is sent.

**Use immutable tags in the destination repository.** Yumdrake never overwrites the version tag knowingly: it checks it at the plan, before copying and right before the put, and it locks the tag against its own other runs. But ECR has no conditional put, so on a repository with mutable tags another writer could still move the tag between the last read and the put. Only immutable tags make that impossible. The plan has a check, `destination tags`, that says when the repository's tags are mutable.

If the step ends **unknown**, use **Check again**: the step reads the destination, and if the image is there it ends well.

## Copy to more regions

`to_regions` copies the image also into a repository of the same name in each listed region of the environment's account:

```yaml
    to_regions: [us-west-2, eu-west-1]
```

- The list has 1 to 10 literal regions: no placeholders and no duplicates.
- The region of the service's `ecr_repository` is always copied first. Listing it again changes nothing.
- Each listed region must already have the repository, or the plan fails. The plan lists what will happen in each region.
- The destination account's `ecr_promote_destination_repository_arns` must list the repository in every listed region: see [Access for ecr-promote](connect-an-aws-account.md#access-for-ecr-promote).
- The version tag and the extra `tag` are locked in every region.
- Regions are copied one after another. If one fails, the step stops and the regions already copied keep their image.

## Stop images with vulnerabilities

`scan` reads the ECR scan findings of the exact source digest, from basic or enhanced scanning, and decides from them before anything is copied:

```yaml
    scan: {fail_on: critical, approve_on: high, approve: {groups: [security]}}
```

- `fail_on` is `low`, `medium`, `high` or `critical`. A finding of that severity or worse fails the leg before anything is copied.
- `approve_on` is the same values, and must be below `fail_on`. A finding of that severity or worse asks for an approval before the copy. `approve` names who may approve: `groups` (group names) and `users` (email addresses); `required` (next to `approve`, default 1) is how many distinct people must approve. The person who started the run never counts.
- Give at least one of `fail_on` or `approve_on`.
- `wait` (default `10m`, from `1s` to `2h`) is how long the leg waits for a scan that has not finished. An image with no scan at all (scan on push off, no enhanced scanning) is waited for the same way. After that the image counts as unscanned.
- `allow_unscanned` (default `false`): an unscanned image fails unless it is `true`. A failed scan, an unsupported image, expired scan eligibility, unavailable findings and any other status ECR reports also count as unscanned, and fail at once without waiting.
- Informational, undefined and untriaged findings are listed but never decide.
- The plan lists the findings (CVE, severity, package and fixed version; at most 100, with the counts of all of them). A plan whose scan is complete and already reaches `fail_on`, or whose image will not be scanned (failed, unsupported or expired) while `allow_unscanned` is `false`, fails its check, so the run does not start. A scan that has not finished passes the plan: the leg waits for it.
- For a multi-architecture image, the findings of every image in it are judged.
- The leg reads the findings again before copying. The gate runs even when the image is already in the destination.
- The time spent waiting for a scan or an approval does not count against the step's `timeout`.
- The source account's deployment role needs `ecr:DescribeImageScanFindings` on the source repositories. See [Access for ecr-promote](connect-an-aws-account.md#access-for-ecr-promote).
- `sources` (default `[ecr]`, so existing jobs are unchanged) also reads the Snyk findings of the image when it lists `snyk`: `scan: {sources: [ecr, snyk], fail_on: critical}`. Findings of every source go through the same gate, and the worst one decides. It needs a Snyk connection. See [Check images with Snyk](check-images-with-snyk.md).

## Require ECR's signing record

`signed_by` reads ECR's own managed-signing record for the exact source digest and requires it before anything is copied:

```yaml
    signed_by: {profile: "arn:aws:signer:eu-central-1:111122223333:/signing-profiles/yumdrake_images", wait: 10m}
```

- `profile` is an AWS Signer signing profile ARN, `arn:aws:signer:<region>:<account>:/signing-profiles/<name>`, optionally followed by `/<version>`. The value is literal.
- The record must be `COMPLETE` for that profile. `IN_PROGRESS` is waited for up to `wait` (default `10m`, from `1s` to `2h`), and then the leg fails.
- `FAILED`, no record for the profile, or a record without a status fails the leg before anything is copied. The error carries the status, for example `FAILED (code): reason`.
- This checks ECR's own signing record (ECR managed signing, where registry signing rules sign images on push). It is not a cryptographic verification of the signature. An image signed by hand with the notation CLI has no record, so it fails.
- The record is read in the source account and region with that account's deployment role, which needs `ecr:DescribeImageSigningStatus` on the source repository. See [Access for ecr-promote](connect-an-aws-account.md#access-for-ecr-promote).
- The leg checks `signed_by`, then `scan`, then copies. The time spent waiting for a signing does not count against the step's `timeout`.
- Without `signed_by` there is no signing check, and the plan does not mention signing. The plan shows the profile and the status, and fails its check at once on `FAILED` or a missing record.

## Things to know

- Restore does not cover `ecr-promote`: nothing is removed. An extra `tag` that moved is not moved back (the log says where it was).
- Signatures, attestations and other referrers are not copied, and layers that live outside the registry are refused.
- A repository with immutable tags refuses an extra tag that would move.
- A layer that is lost mid-upload (an answer that never came for a part or for completing the layer) is copied again from its first byte, and the first range asked from the source is larger than a part and partly unused. Both are only wasteful, not wrong.
- Download links must be https and redirects are refused, so the step does not work against a local AWS emulator that hands out http links.
- A layer with no bytes cannot be copied through the ECR API (ECR cannot complete an upload with no part); the step fails once, up front, naming it. Layers that are non-distributable or live outside the registry are refused.
