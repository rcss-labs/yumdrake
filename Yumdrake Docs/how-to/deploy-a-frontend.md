# Deploy a frontend

This page shows how to deploy a website that is built when you deploy: get a build and its config from S3, build it, publish it, clear the CDN and check the address. It is the whole path from a build in a bucket to a page that people see. The YAML is explained in [Write the YAML files](write-the-yaml-files.md); here you see how the pieces fit and what to do when a step fails.

## What you need set up

- **A build bucket** with one folder for each version and the build in it, such as `site/2.1.0/site.zip`. Yumdrake lists the folders as the versions to choose from.
- **A site bucket** for each environment, and, if you use one, a CloudFront distribution in front of it.
- **The Yumdrake setup for these actions.** Your administrator needs to set the workspace bucket and, for `run-code`, the runner's task settings. The lists of what is needed are in [Configuration](../configuration.md#what-to-set-up-for-each-action-at-a-glance) and [Installation](../installation.md#terraform-example-on-ecs). Without them the plan fails with a check that names what is missing.
- **Connected AWS accounts.** Every account the files and the site are in is connected, as in [Connect an AWS account](connect-an-aws-account.md).
- **The permission to run** the job in the environment.

## The service file

The website is a service without ECS fields. It names where its builds are and holds the values of each environment.

```yaml
apiVersion: yumdrake/v1
kind: Service
name: site
versions:
  pattern: '^\d+\.\d+\.\d+$'
  from: s3://example-builds/site/{version}/site.zip
  account: "111111111111"
environments:
  dev-01:
    vars:
      site_bucket: example-site-dev
      distribution_id: E1DEV0EXAMPLE
      site_url: https://dev.example.com/
  prod-01:
    vars:
      site_bucket: example-site-prod
      distribution_id: E1PROD0EXAMPLE
      site_url: https://www.example.com/
```

The versions are the folders of `example-builds/site/` that look like `2.1.0` and hold `site.zip`. The build bucket is in account `111111111111`, so that account reads it for every environment.

## The job

The job reads a build and a config file, builds in a container, publishes, clears the cache and checks the address.

```yaml
apiVersion: yumdrake/v1
kind: Job
job: deploy-site
title: "Deploy the site"
folder: Frontend

environment:
  labels: [dev, prod]

groups:
  site:
    label: The site
    services: [site]

approval:
  when:
    labels: [prod]

steps:
  - name: get-build
    use: s3-action
    do: get
    group: site
    from: "s3://example-builds/site/{version}/site.zip"
    from_account: "111111111111"
    to: site.zip
  - name: build
    use: run-code
    group: site
    image: curlimages/curl:8.23.0
    keep: [public]
    timeout: 20m
    needs:
      - step: get-build
        scope: service
    code: |
      unzip -q site.zip -d src
      (cd src && sh build.sh)
      mkdir public
      cp -r src/dist/. public/
      files=$(find public -type f | wc -l)
      if [ "$files" -lt 10 ]; then
        echo "only $files files were built, at least 10 are expected" >&2
        exit 1
      fi
  - name: publish
    use: s3-publish
    group: site
    from: public
    to: "s3://{site_bucket}/site/"
    needs:
      - step: build
        scope: service
  - name: clear-cache
    use: cf-invalidation
    group: site
    distribution: "arn:aws:cloudfront::{account}:distribution/{distribution_id}"
    needs:
      - step: publish
        scope: service
  - name: check
    use: verify
    group: site
    url: "{site_url}"
    stable_for: 30s
    needs:
      - step: clear-cache
        scope: service
```

The job asks for approval in `prod`, like a deployment of any other service. The code in `build` is the part to change for your site: it unpacks, builds, collects the files in `public` and stops if there are too few.

## Build from a git branch

Some sites are not built into a bucket by a pipeline: their source is in a GitHub repository, and the branch is the version, such as `release/2.1` or `dev`. Use a `git-checkout` step instead of `s3-action get`, and list the branches as the versions.

The service lists the repository's branches that match the pattern:

```yaml
apiVersion: yumdrake/v1
kind: Service
name: site
versions:
  from: github://example-org/example-app
  pattern: '^(dev|release/.+)$'
environments:
  dev-01:
    vars:
      site_bucket: example-site-dev
      distribution_id: E1DEV0EXAMPLE
      site_url: https://dev.example.com/
```

The job checks the branch out, builds it, publishes the result and clears the cache. Only the first two steps differ from the job above:

```yaml
steps:
  - name: checkout-app
    use: git-checkout
    group: site
    repo: example-org/example-app
    ref: "{version}"
    to: app
  - name: build
    use: run-code
    group: site
    image: node:22.12-alpine
    path: app
    keep: [app/dist]
    timeout: 20m
    needs:
      - step: checkout-app
        scope: service
    code: |
      npm ci
      npm run build
  - name: publish
    use: s3-publish
    group: site
    from: app/dist
    to: "s3://{site_bucket}/site/"
    needs:
      - step: build
        scope: service
  - name: clear-cache
    use: cf-invalidation
    group: site
    distribution: "arn:aws:cloudfront::{account}:distribution/{distribution_id}"
    needs:
      - step: publish
        scope: service
```

What to know:

- The GitHub connection of the owner (`example-org`, in **Admin, GitHub**) reads the repository. It needs read access to its contents: a token with read access to the repository, or, for a GitHub App, the **Contents: read** permission with the repository selected. See [Connect GitHub](connect-github.md).
- The plan turns the chosen branch into a commit and shows `example-org/example-app@release/2.1 → <commit>`. The run builds exactly that commit, so a push to the branch after the plan does not change what is built; plan again to pick it up.
- The whole repository is checked out into the workspace folder `app`, without its git history. `run-code` runs inside it because of `path: app`. The workspace limits apply (`YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES` and `YUMDRAKE_WORKSPACE_MAX_ENTRIES`), and a repository that contains a symbolic link fails the step and names the link.
- A `git-checkout` step reads GitHub and changes nothing, so a failed or cancelled build leaves nothing to clean up. A tag works as the `ref` too, but the version list shows branches only.

## Run it

In the web application, open the job, choose the environment and pick a version. The version picker lists the folders of the build bucket (or, with `versions.from: github://`, the branches), newest first. Select **Run**. From the command line:

```sh
yumdrake run deploy-site --env dev-01 --set site=2.1.0 --watch
```

## What the plan shows

Before anything changes, the plan lists each step for the service in plain words, with the placeholders filled in:

- the object it will copy, with its size, and the account that reads it, or the repository and commit a `git-checkout` will build;
- the image the build runs in, the files it keeps and a short fingerprint of the code (the code itself is in the job file);
- where the site will be published, with which account, and that the files it replaces or removes are saved first. The files to change are known only after the build, so the plan cannot list them;
- the paths of the distribution that will be invalidated, and the address that will be checked;
- any other AWS account the run changes, and why it needs an approval.

The checks tell you early that the version exists, that the files can be read, that the site bucket answers, that the distribution exists and that the runner can start the build.

## When a step fails

| The step | What it says | What to do |
| --- | --- | --- |
| `get-build` | `the object changed since planning` | The build was replaced after the plan. Nothing was changed. Plan and run again. |
| `checkout-app` | `branch or tag "x" not found in o/r` or `no GitHub connection for owner "o"` | The plan could not read the branch. Pick an existing branch, or add or fix the connection in **Admin, GitHub**. |
| `checkout-app` | `unsafe archive entry: "..." is a link` | The repository holds a symbolic link, which the workspace never keeps. Remove the link from the repository. |
| `build` | The log shows your code's output. Status 98 means a path in `keep` was not produced. | Read the log. Fix the code or the build. Nothing was published. |
| `build` | Status 96 or 97 | Yumdrake could not start the container or load its files. See [Troubleshooting](../troubleshooting.md#frontend-steps). |
| `publish` | `refusing to publish N files over M ...` | The build is much smaller than the live site. Look at the build. Nothing was changed. |
| `publish` | `the site changed while it was being published: <key>` | Something else wrote there. The step is `unknown`. Check the site, then Check again or Reconcile. |
| `clear-cache` | `the invalidation did not complete within ...` | CloudFront may still finish it. Run the step again later or look in CloudFront. |
| `check` | `<url> answered 404, expected 200`, or `could not reach <url>` | The page is not at that address yet, or the runner cannot reach it. |

A run that failed after the publish leaves the new files in place. To go back, use **Restore** on the run: it puts back the files the publish replaced or removed and removes the files it added, leaving alone anything changed since. See [Restore a previous version](restore-a-previous-version.md). A failed `build` changes nothing outside the workspace, so there is nothing to restore.

## Other jobs

- To publish a folder that already exists in S3, use `s3-action get` of the folder and `s3-publish`. See the recipe [Publish a ready-made folder](write-the-yaml-files.md#publish-a-ready-made-folder).
- An environment with two CDNs in front of the same bucket can list both ARNs in `distributions` of the `cf-invalidation` step, instead of writing two steps.
- To clear the CDN without publishing, use the recipe [Clear a CDN path after a deploy](write-the-yaml-files.md#clear-a-cdn-path-after-a-deploy).
- To publish into another account, read [Working across AWS accounts](write-the-yaml-files.md#working-across-aws-accounts) first.
