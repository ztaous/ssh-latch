# Development

## Build

Requirements:

- macOS or Linux
- `/usr/bin/ssh`
- Go 1.26 or later
- Make

From the repository root, run:

```sh
make build
build/ssh-latch --version
```

The first build may download Go modules. The build produces `build/ssh-latch`
and a relative `build/agent-ssh` symlink. For a local installation, see
[Installation](../README.md#installation).

`--version` reports the output of `git describe --always --dirty` or
`dev` outside a checkout. Set `VERSION` at build time to override it.

## Tests

Additional requirements:

- Python 3.9 or later
- `pgrep`
- Pseudo-terminals
- Loopback networking
- A C compiler for Go's race detector

```sh
make check
```

`make check` covers formatting, dependencies, `go vet`, unit and
integration tests with and without the race detector, and a short
fuzzing run.

To run individual suites:

```sh
go test ./...
go -C integration test -count=1 ./...
make fuzz
```

Integration tests use the system SSH client, disposable keys and a
loopback server. The server accepts a fixed set of commands and provides
no login shell. Its SSH library is a test dependency only.

### Silent connections

The default suite covers sudden connection loss. This separate test
measures how long OpenSSH takes to detect an unresponsive server.
Allow about a minute.

```sh
SSH_LATCH_TEST_KEEPALIVE=1 go -C integration test -count=1 -v -run '^TestSilentTransport$'
```

### Client verification

`make check` skips OpenCode by default. Before release, run the suite
with OpenCode V2 installed on both macOS and Linux:

```sh
SSH_LATCH_TEST_OPENCODE=1 make check
```

`TestOpenCode` runs the client in standalone mode with a disposable
home directory and a scripted local provider. It needs no model credentials.

The test covers manual rules, automatic setup and teardown, permissions
for chained commands, settings reloads, interruption and reopening.

## Architecture

`ssh-latch open` runs a foreground broker for one alias. The broker starts
a dedicated [OpenSSH master](https://man.openbsd.org/ssh_config#ControlMaster)
and a temporary guard. If the broker dies, the guard terminates the
master's process group.

`agent-ssh` connects to the broker over a Unix socket.
Each command runs in a separate session on the same SSH connection.
Up to four sessions can run at once.

```mermaid
sequenceDiagram
    participant H as agent-ssh
    participant B as Broker
    participant M as OpenSSH master
    participant R as Remote host
    B->>M: Start master
    M->>R: Connect and authenticate
    B->>M: Verify master identity
    loop Each successful command
        H->>B: Alias and command
        B->>M: Request a new session
        M->>R: Run command
        R-->>M: Output and exit status
        M-->>B: Output and exit status
        B-->>H: Output and exit status
    end
    Note over B,M: Latch closes or expires
    B->>M: Terminate master
```

Before requesting a session, the broker:

1. Checks the deadline and reserves a command slot.
2. Verifies the master's process ID using version 4 of the
   [OpenSSH control protocol](https://github.com/openssh/openssh-portable/blob/V_10_3_P1/PROTOCOL.mux).
3. Waits for `agent-ssh` to confirm readiness.
4. Checks the deadline again.

`agent-ssh` never reconnects or replays a command after
[connection loss](../SECURITY.md#revocation-and-failure).

## Repository layout

| Path | Responsibility |
| --- | --- |
| [`cmd/ssh-latch`](../cmd/ssh-latch) | Entry point for both command names and the guard |
| [`internal/latch`](../internal/latch) | Command line, access checks, streams and process supervision |
| [`internal/local`](../internal/local) | Local files, installation checks, sockets and clocks |
| [`internal/opencode`](../internal/opencode) | Optional OpenCode setup and removal |
| [`internal/openssh`](../internal/openssh) | Configuration checks and OpenSSH control protocol |
| [`internal/install`](../internal/install) | Installation, upgrades and removal |
| [`integration`](../integration) | SSH server, terminal, installation and client tests |

## Platform coverage

| Platform | Verification | OpenSSH | OpenCode |
| --- | --- | --- | --- |
| macOS ARM64 | Native tests | 10.3p1 | 2.6.7 |
| Linux x86-64 | Native tests | 10.6p1 | 2.6.7 |
| macOS x86-64 | Build only | — | — |
| Linux ARM64 | Build only | — | — |

Both [OpenCode setup methods](clients.md#opencode-v2) have been verified
on macOS ARM64. Only manual setup has been verified on Linux x86-64.

Older OpenSSH versions may lack options or control protocol features
that SSH Latch uses.
