# Pass a value from one step to the next

This page shows how a `run-code` step works something out (a bundle hash, a migration number, a URL) and a later step uses it. The fields are in the [YAML reference](../yaml-reference.md#outputs).

## What you need

- A job with a `run-code` step and a later step of the same group that needs it.
- A value that is not a secret. Outputs are stored with the leg and shown on the run page and in the log.

## 1. Declare the outputs and write them

List the names under `outputs` and append one `name=value` line for each to the file named by `$YUMDRAKE_OUTPUTS`:

```yaml
- name: build
  use: run-code
  group: frontends
  image: node:22.11-slim
  code: |
    npm ci && npm run build
    echo "bundle=$(cat dist/hash.txt)" >> "$YUMDRAKE_OUTPUTS"
  outputs: [bundle]
```

The file is empty when the code starts. Yumdrake reads it only after the code exits 0. Each declared name must be written once. A value is at most 1024 characters, on one line, with no control characters; the whole file is at most 16 KiB. A step with `outputs` cannot use `cache: true`, because a reused build runs no code.

## 2. Read them in a later step

Write `{steps.<step>.<name>}` in a field of a step that needs the producing step, in the same group:

```yaml
- name: tell
  use: slack-message
  group: frontends
  channel: "#deploys"
  text: "{service} built bundle {steps.build.bundle}"
  needs: [build]
```

It works in the values of `env` of a `run-code` step, `text` of `slack-message`, the items of `command` of `ecs-run-task`, `payload` of `lambda-invoke` and `body` of `http-request`. Nowhere else: a value that exists only after the run has started cannot change a lock, an account, a location or what an approver approves. To use a value in code, pass it through `env` and read the variable. In a `payload` or a `body` the value must sit inside a JSON string, and it is escaped once only: inside a string that itself holds JSON, a value with a `"` changes the inner JSON. An output has no `pattern` to restrict it, so have the code write a value of a known shape (a hash, a number) when it is used like this.

Every service gets the value its own producing leg wrote. The plan shows the placeholder and marks the field `filled in during the run`; the log of the leg shows the filled-in field.

## 3. What goes wrong

| Message | Meaning |
| --- | --- |
| `step "tell" uses {steps.build.bundle}, but does not need step "build"` | Add `build` to `needs`, directly or through other steps. |
| `step "build" declares no output "bundle"` | Add the name to `outputs` of `build`. |
| `{steps.build.bundle} cannot be used in <field>: the value is not known when the run is planned` | Use it only in one of the fields above. It does not work in the `url` or the `headers` of an `http-request` step, only in its `body`. |
| `line 2: "x" is not a declared output` and similar | The file the code wrote is wrong; the line is named, never the value. |
| `output "x" holds the value of a secret` | A value contained a secret of the step. Nothing was stored. Do not write secrets to outputs. Only the secret, its lines and its base64 form are recognised, not other encodings such as hex. |
| `output "x" holds a signed link` | A value held a link made for the task, or an `X-Amz-` parameter. |

## Use what another action found

Some actions give outputs without declaring them: the version `lambda-deploy` published, the answer of `lambda-invoke` and of `http-request` (`status` and `result`), the task `ecs-run-task` ran, the commit `git-checkout` checked out, and more. The [reference](../yaml-reference.md#outputs-of-other-actions) lists them. Read them as above:

```yaml
- name: deploy-fn
  use: lambda-deploy
  group: functions
- name: tell
  use: slack-message
  group: functions
  channel: "#deploys"
  text: "published version {steps.deploy-fn.version}"
  needs: [deploy-fn]
```

A misspelt name says what the action has: `step "deploy-fn" (lambda-deploy) has no output "versoin"; it has: version, code_sha256`. `outputs:` is only for `run-code`. The `result` of `lambda-invoke` is whatever the function returned (cut to 1024 characters, control characters removed): keep it free of anything private, because it is shown on the run page and in the log. If it holds a secret of the run (the whole value, its lines or its base64 form, not one field of a JSON secret), a signed link, or the secrets cannot be read to check, it is not stored at all: a step that reads it fails with `wrote no value for output "result"`, and the log says why by the name of the output. An empty answer is stored empty and reads as an empty string. In a `payload` a JSON answer goes in as an escaped string, not as an object. The `result` of `http-request` is the first 1024 characters of the other system's answer, and it is masked with the secrets of the run before it is stored, so a secret the other side echoed reads `***`. It is settled by the same checks as the `result` of `lambda-invoke`. An output can go into the `body` of a later `http-request` (inside a JSON string), for example an id the first request returned; it cannot go into its `url` or `headers`.

## Not covered

Outputs in `when` or in S3 locations or accounts, outputs across groups or runs, structured outputs, outputs of `verify`, `slack-message` and the EC2, ASG and events actions, and secret outputs.
