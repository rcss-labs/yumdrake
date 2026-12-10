# yumdrake CLI

`yumdrake` is the command-line client for a Yumdrake server. It lists jobs, starts runs and shows their results from a terminal or a script. This is the client only. It is not the server, and it needs a running Yumdrake server to talk to.

## Install

Each command downloads the release archive for your system, checks it against the release's `checksums.txt`, and installs the `yumdrake` binary. It installs into `/usr/local/bin` if you can write there, and into `~/.local/bin` otherwise.

Linux x86_64 (amd64):

```sh
curl -fsSL https://raw.githubusercontent.com/rcss-labs/yumdrake/main/cli/install.sh | bash -s -- --os linux --arch amd64
```

Linux arm64:

```sh
curl -fsSL https://raw.githubusercontent.com/rcss-labs/yumdrake/main/cli/install.sh | bash -s -- --os linux --arch arm64
```

macOS Intel (amd64):

```sh
curl -fsSL https://raw.githubusercontent.com/rcss-labs/yumdrake/main/cli/install.sh | bash -s -- --os darwin --arch amd64
```

macOS Apple Silicon (arm64):

```sh
curl -fsSL https://raw.githubusercontent.com/rcss-labs/yumdrake/main/cli/install.sh | bash -s -- --os darwin --arch arm64
```

To let the script detect your system:

```sh
curl -fsSL https://raw.githubusercontent.com/rcss-labs/yumdrake/main/cli/install.sh | bash
```

The script needs `curl`, `tar` and `sha256sum` (or `shasum`). It never runs `sudo`.

### Pin a version

The default is the newest CLI release. To install a specific one, add `--version`:

```sh
curl -fsSL https://raw.githubusercontent.com/rcss-labs/yumdrake/main/cli/install.sh | bash -s -- --version cli-v0.1.0
```

`v0.1.0` and `0.1.0` work too.

### Install to another directory

```sh
curl -fsSL https://raw.githubusercontent.com/rcss-labs/yumdrake/main/cli/install.sh | bash -s -- --dir "$HOME/bin"
```

If the directory is not on your `PATH`, the script says so.

### Other options

Run the script with `--help` to see all options. Two more are useful:

- `--repo OWNER/NAME` (or the environment variable `YUMDRAKE_REPO`) downloads from another repository, such as a private fork. For a private repository, set `GITHUB_TOKEN` to a token that can read it, or sign in with `gh auth login`. The token is only sent to the GitHub API and is never printed.
- If GitHub answers that you are over the rate limit, use `--version` (it skips the release list) or set `GITHUB_TOKEN`.

### Verify

```sh
yumdrake version
```

### Uninstall

Delete the binary and your settings:

```sh
rm "$(command -v yumdrake)"
rm -r ~/.config/yumdrake
```

### Download by hand

1. Open the [releases page](https://github.com/rcss-labs/yumdrake/releases) and pick a release whose tag starts with `cli-v`.
2. Download `yumdrake_<os>_<arch>.tar.gz` for your system (`linux` or `darwin`, `amd64` or `arm64`) and `checksums.txt`.
3. Check the archive: `grep yumdrake_<os>_<arch>.tar.gz checksums.txt | sha256sum -c` (on macOS: `... | shasum -a 256 -c`). It must print `OK`.
4. Unpack it with `tar -xzf yumdrake_<os>_<arch>.tar.gz`, and move `yumdrake_<os>_<arch>/yumdrake` to a directory on your `PATH`.

## First steps

Set up a connection to your server:

```sh
yumdrake configure
```

It asks for the server URL. Then you can sign in in the browser, paste a CLI token, or do that later.

To set it up without questions (the token is read from standard input):

```sh
yumdrake configure --profile prod --server https://yumdrake.example.com --with-token < token.txt
```

Profiles let you keep several servers:

```sh
yumdrake configure list
yumdrake configure use prod
yumdrake configure remove old
```

Use `--profile NAME` on any command, or set `YUMDRAKE_PROFILE`, to pick a profile for one call. The environment variables `YUMDRAKE_SERVER` and `YUMDRAKE_TOKEN` override the server and token from the profile.

Sign in and check who you are:

```sh
yumdrake login
yumdrake whoami
```

Everyday commands:

```sh
yumdrake jobs list
yumdrake run JOB --env ENV --set GROUP=VERSION --watch
```

See [`Yumdrake Docs/cli-reference.md`](../Yumdrake%20Docs/cli-reference.md) for every command. To check Yumdrake files before you commit them, use `yumdrake-validate`, which is built from the main repository (`make build`).

## Releasing

Maintainers publish a release by pushing a tag that starts with `cli-v`:

```sh
git tag cli-v0.1.0
git push origin cli-v0.1.0
```

The `cli-release` workflow runs the tests, builds the four archives with the version from the tag, and creates the GitHub release with the archives and `checksums.txt`. A tag that starts with `v` publishes the server images instead and does not build the CLI.
