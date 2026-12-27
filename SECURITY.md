# Security model

An open latch grants shell access with the remote account's privileges.
Use a dedicated account to limit access to files, credentials,
administrative tools and other systems.

## Scope of access

SSH Latch checks the local user ID. Every process running as that user
with access to the agent socket shares the latch. There is no isolation
between agents, projects or conversations.

| Request through `agent-ssh` | Allowed |
| --- | --- |
| Run a non-interactive command as the selected user | While open |
| Log in or reconnect | No |
| Override SSH options, destination or account | No |
| Request a terminal, forwarding, tunnel or transfer subsystem | No |
| Open, extend or close a latch | No |

These limits apply to SSH requests. A remote command can still copy
data, make network connections, create credentials or start a process
that outlives the latch.

## OpenSSH configuration

Check the alias, host, port, user and host key policy before running
`ssh-latch open`. OpenSSH may authenticate automatically, and the latch
can accept commands before `OPEN` appears in the terminal.

### Connection requirements

- Use a direct connection. SSH Latch rejects active `ProxyJump`,
  `ProxyCommand`, `RemoteCommand` and `SetEnv` settings.
- Set `StrictHostKeyChecking` to `yes`, `ask` or `accept-new`.
  `accept-new` trusts new keys automatically. Investigate a changed key before
  connecting.
- OpenSSH starts in a private working directory. Use absolute paths for
  identity files and authentication helpers. Known hosts files must
  resolve to absolute paths without spaces because `ssh -G` omits quotes.

### Configuration checks

SSH Latch runs `ssh -G` to resolve the alias, then runs it again with
the host, user, port and host key policy set explicitly. If the two
configurations differ, `open` stops.

`Match exec` can run local code during both checks and again at login.
Use only trusted commands with consistent results.

Each latch has its own OpenSSH master connection. SSH Latch disables
forwarding, tunnels, `LocalCommand`, backgrounding, connection persistence
and inherited debug logging. Other SSH sessions are independent.

## Local access

Use SSH Latch only with trusted agents. A process with your local
privileges may also be able to use your SSH credentials, connect to
other control sockets or replace the executable. A foreground terminal
cannot prove who started `ssh-latch open`.

### Sockets

The `ssh-latch` broker uses Unix sockets under `~/.local/run/ssh-latch/`.
Limit any sandbox exception to the [agent socket for the chosen alias](docs/clients.md#claude-code-on-macos).

| Directory | What the socket allows |
| --- | --- |
| `agent/` | Run commands through the latch |
| `operator/` | Check status and close the latch |
| `master/` | Use the full [OpenSSH control protocol](https://github.com/openssh/openssh-portable/blob/V_10_3_P1/PROTOCOL.mux) |

### Directory permissions

Use a local filesystem that supports Unix sockets and file locking.
`HOME` must be a stable absolute path without `%`, `$` or line breaks.

- You must own `HOME`, `~/.local` and `~/.local/run`. Only the owner
  may write to them.
- The runtime path below `HOME` must contain no symlinks.
- You must own `~/.local/run/ssh-latch/` and its subdirectories.
  Each must have mode `0700`.

## Revocation and failure

Closing a latch stops new requests and disconnects active sessions.
**Remote jobs may continue.** If the connection drops before a command
returns, [check its effects](docs/commands.md#results-and-recovery)
before retrying.

### Expiry and connection loss

The broker checks the deadline before sending each command. Sleep counts
toward the deadline. If the latch expires during sleep, the broker closes
it when the machine wakes.

OpenSSH probes an unresponsive server every 15 seconds and allows three
unanswered probes. Individual commands have no separate timeout.

### Process and terminal failure

The broker monitors the OpenSSH master and a guard process. If the broker
dies, the guard terminates the master's process group.
A detached authentication helper can survive.

The guard covers a single process failure. It cannot protect against
forced suspension, a frozen machine, hostile local code or simultaneous
loss of both the broker and the guard.

If activity stops updating, [check status](docs/commands.md#check-status)
from another terminal. Treat unverified access as active.

If the terminal session ends during authentication, echo may stay off.
Use a fresh terminal for sensitive input.

## Command history and output

Keep secrets out of command arguments. Process listings, shell history,
client transcripts, authentication helpers and remote logs may expose them.

The activity display omits command text and output. A slow terminal can
miss events.

Remote output can contain terminal control sequences or imitate local
error messages. Treat it as untrusted.
