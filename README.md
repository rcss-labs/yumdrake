# Yumdrake

Yumdrake is a YAML-driven deployment tool for Amazon ECS. It puts the right config files in place and rolls a new image version onto ECS services, a narrow job that general-purpose CI servers handle slowly.

DevOps engineers describe environments, services and jobs in YAML. QA, developers and DevOps run those jobs from a web page or from the `yumdrake` command line tool, and see what a run will change before it starts: versions, config files and key names, and the result of the checks. Sensitive environments can require a second person to approve the plan.

It is made of a Go orchestrator (API, web application and engine), runners that do the work, a React web application and a CLI. It runs with Docker Compose on one host, or on ECS with the Terraform example.

## Try it

With Docker and Compose installed, from the repository root:

```sh
make demo        # builds and starts the demo; the first build takes a few minutes
```

Open <http://localhost:18280> and sign in as `admin@demo.yumdrake.test` with the password `demo-admin-password`. The demo runs the real deployment steps against a local AWS emulator, so nothing real is touched, and it refuses to run anywhere but localhost. The sample frontend is built, published and checked for real too: open "Deploy the site" in the folder Frontend. Stop the demo with `make demo-down`.

The [Quick start](Yumdrake%20Docs/quick-start.md) goes through the demo and through a first real deployment with Docker Compose.

## Documentation

The full documentation is in [Yumdrake Docs](Yumdrake%20Docs/README.md):

- [Introduction](Yumdrake%20Docs/introduction.md) and [Concepts](Yumdrake%20Docs/concepts.md)
- [Installation](Yumdrake%20Docs/installation.md), [Configuration](Yumdrake%20Docs/configuration.md) and the [YAML reference](Yumdrake%20Docs/yaml-reference.md)
- [How-to guides](Yumdrake%20Docs/README.md#do-things), the [CLI reference](Yumdrake%20Docs/cli-reference.md) and the [API reference](Yumdrake%20Docs/api-reference.md)
- [Operations](Yumdrake%20Docs/operations.md), [Security](Yumdrake%20Docs/security.md) and [Troubleshooting](Yumdrake%20Docs/troubleshooting.md)
- [Contributing](Yumdrake%20Docs/contributing.md)

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## License

Yumdrake is free software, licensed under the GNU Affero General Public License v3.0 only. See [LICENSE](LICENSE).
