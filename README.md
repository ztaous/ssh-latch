# SSH Latch

Temporary, operator-controlled SSH access for coding agents.

`ssh-latch open` starts a dedicated SSH connection. A trusted coding
agent can run commands over it with `agent-ssh` until you close the
latch or it expires.

`agent-ssh` cannot log in or extend access. An ordinary SSH login never
opens a latch. The remote host needs no additional software.

**Access is shared.** Any process running as your local user that can
reach the [agent socket](SECURITY.md#local-access) can run shell commands
as the remote user.

## Installation

Requirements:

- macOS or Linux
- `/usr/bin/ssh`
- Go 1.26 or later
- Make

From the repository root:

```sh
make install
```

The installer places `ssh-latch`, the `agent-ssh` symlink and a private
receipt in `~/.local/bin`. It leaves shell and client settings unchanged.
Use [`BINDIR`](docs/commands.md#installation-directory) to install elsewhere.

Add the installation directory to `PATH` if needed. Check that both
commands resolve to that directory:

```sh
command -v ssh-latch
command -v agent-ssh
ssh-latch --version
```

## Quick start

Replace `dev-server` with an SSH alias that connects directly to the host.

**Running `open` authorizes access.** OpenSSH may log in without prompting.
Check the host, port, account and [host key policy](SECURITY.md#openssh-configuration)
first.

### Open a latch

```sh
ssh-latch open dev-server --duration 30m
```

After authentication, the first line shows the alias and destination:

```text
OPEN  dev-server  dev@dev.example.com:22
```

Keep this terminal open to monitor activity. Without `--duration`,
access [lasts one hour](docs/commands.md#lifetime-and-terminal-controls).

### Run commands

In a second terminal:

```sh
ssh-latch status dev-server
agent-ssh dev-server 'whoami'
agent-ssh dev-server 'pwd'
```

Both remote commands use the same connection. Each runs in a new shell.

### Close the latch

Press `Ctrl+C` in the first terminal or run `ssh-latch close dev-server`
in the second. Closing disconnects active sessions. Remote processes
may continue.

Run `ssh-latch status dev-server` to confirm closure. It should print
`dev-server is closed` and exit with code `1`. If it reports
`cannot verify latch state`, follow the [recovery steps](docs/commands.md#unverified-state).

## OpenCode setup

To allow `agent-ssh` without repeated prompts in OpenCode V2, check
the [requirements](docs/clients.md#automatic-setup) and close all latches.

```sh
ssh-latch setup opencode dev-server
```

The preview shows the permission rules and the instructions OpenCode
will load in every project, even when the latch is closed. Review both
before confirming. [Verify permissions](docs/clients.md#verify-permissions)
in a disposable project first.

For a single OpenCode project or Claude Code on macOS, see the
[client guide](docs/clients.md).

## Updates and removal

Close all latches before updating or uninstalling.

**Update:** Run `make install` from the new source tree. See
[installation recovery](docs/commands.md#installation-conflict-or-interrupted-upgrade)
if the update fails.

**Uninstall:**

1. If you used OpenCode setup, run `ssh-latch teardown opencode dev-server`.
2. [Remove any remaining client permissions](docs/clients.md#removal).
   Another program at the same path could inherit them.
3. Run `make uninstall`.

## Reference

- [Commands and troubleshooting](docs/commands.md)
- [Coding agent integration](docs/clients.md)
- [Security model](SECURITY.md)
- [Build, tests and architecture](docs/development.md)

## License

[MIT](LICENSE)
