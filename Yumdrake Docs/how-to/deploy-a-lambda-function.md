# Deploy a Lambda function

This page shows how to deploy a Lambda function with Yumdrake, and how to call it afterwards. The YAML is explained in [Write the YAML files](write-the-yaml-files.md#action-lambda-deploy); here you see the three ways to give a package, what the plan shows and what to do when a step fails.

## Before you start

- The function and the alias (when you use one) exist. Yumdrake does not create functions or aliases.
- In the target account, `enable_lambda` is `true` and the function is in `lambda_function_names`. See [Connect an AWS account](connect-an-aws-account.md).
- The service has a `lambda` block in the environment:

```yaml
environments:
  prod-1:
    lambda:
      function: orders-handler-prod
      region: eu-central-1
```

Only services that have the block get a leg of `lambda-deploy` and `lambda-invoke`. Yumdrake never changes a function's configuration (environment variables, memory, timeout, layers, role, provisioned concurrency): Terraform owns it, and no step here touches it.

A service with more than one function is in [Several functions](#several-functions) below.

## 1. A zip in S3

```yaml
steps:
  - name: ship
    use: lambda-deploy
    group: fns
    from: "s3://builds-{env}/{service}/{version}.zip"
    alias: live
```

The zip is in a bucket in the function's region. The plan pins the object by version id, so a zip uploaded after the plan is not the one deployed. In a bucket without versioning the plan says so, and the ETag is checked again right before the update.

## 2. From Git, built in the run

```yaml
steps:
  - name: checkout
    use: git-checkout
    group: fns
    repo: example-org/orders
    ref: "{version}"
    to: src
  - name: build
    use: run-code
    group: fns
    image: node:20.11-alpine
    path: src
    code: npm ci && npm run build && cp -r node_modules dist/
    keep: [src/dist]
    needs: [checkout]
  - name: ship
    use: lambda-deploy
    group: fns
    from: src/dist
    alias: live
    needs: [build]
```

The folder `src/dist` is zipped when the step runs. The same files give the same zip and the same hash, so a function that already holds this code is not updated again. A package sent this way may be at most 50 MB; for a bigger one, put the zip in S3. The workspace does not keep file modes: only a top-level `bootstrap` is made executable; when other files must be executable, build a .zip in `run-code` and deploy that. A single file in the workspace is used only when its name ends in `.zip`.

## 3. A container image

```yaml
steps:
  - name: ship
    use: lambda-deploy
    group: fns
    alias: live
```

With no `from`, the step deploys the image of the service's `ecr_repository` at the group's version, pinned by digest. The repository must be in the function's region, the function must be a container image function, and Lambda must be allowed to pull from the repository (see [Connect an AWS account](connect-an-aws-account.md)).

## Several functions

A service can name more than one function in its `lambda` block:

```yaml
environments:
  prod-1:
    lambda:
      functions: [orders-api-prod, orders-worker-prod]
      region: eu-central-1
```

The list has 1 to 20 names, each once, with the same rules as `function`. Write exactly one of `function` and `functions`.

One `lambda-deploy` step puts the same package on every function of the list, in two passes:

1. For each function in turn, its code is updated (unless it already holds the package) and a version is published. No alias moves in this pass.
2. Then each alias is moved, in the order of the list.

All functions must be the same kind, zip or container image; the plan refuses a mix.

If one alias move fails (AWS refuses it, or the alias was changed since the plan), the moves already made are put back, each to the version it held before. The step then fails, naming the function whose move failed and the functions whose aliases were moved back. If putting one back fails too, the step ends unknown and says where each alias is, so you can fix it by hand.

The step's outputs are `versions` rather than `version`: see [Outputs](../yaml-reference.md#outputs).

## Call the function

```yaml
  - name: warm
    use: lambda-invoke
    group: fns
    needs: [ship]
    payload: '{"mode": "warm"}'
    qualifier: live
    expect_text: '"ok":true'
```

On a service with `functions`, `lambda-invoke` names the one function to call with `function:` (for example `function: orders-worker-prod`); without it the file is refused when it is read, with `step "s" uses lambda-invoke on service "orders", which has several functions in environment "dev-1": name one with function:`.

A function error, a status other than 200 or an answer without `expect_text` fails the step. A call that got no answer ends unknown and is not repeated.

## What the plan shows

For `lambda-deploy`: the function, the code hash it holds now, the alias and the version it points at, and the source (S3 object, workspace path or image digest). The checks are `function exists`, `package type matches`, `alias exists`, `source readable` and `restore possible`. A missing permission is named: `the deployment role needs lambda:GetFunction`.

## Restore

Without `alias` the step still publishes a version, but moves no alias. A deploy with an `alias` can be restored: the alias is pointed back at the version it held, but only while it still points at the version the run set. See [Restore a previous version](restore-a-previous-version.md#restore-a-lambda-function). A deploy without `alias` cannot be restored. A deploy of several functions is restored function by function: if an alias was moved before the restore is planned, the restore's plan fails and nothing is restored, as for one function; only an alias moved between the plan and the run is left as it is while the others are restored, and the restore then fails at the end naming it.

To move traffic gradually to a new version, with CloudWatch checked at each step, see [Shift Lambda traffic gradually](shift-lambda-traffic-gradually.md).

## When a step fails

- **`function returned an error (Unhandled)`:** the function ran and failed; the log of the step shows the tail of its log.
- **`the update of function ... failed`:** Lambda could not use the package; the reason code is in the message.
- **Unknown:** see [Handle a failed or unknown run](handle-a-failed-or-unknown-run.md). The deploy finds its own version again and does not publish a second one; the invoke is never repeated.
