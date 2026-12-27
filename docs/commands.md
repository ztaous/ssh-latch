# Command reference

Run `ssh-latch` and `agent-ssh` under the same local account with the
same `HOME`.

| Command | Purpose |
| --- | --- |
| `ssh-latch open ALIAS [--duration DURATION]` | [Open a latch](#open-a-latch) |
| `ssh-latch status [ALIAS]` | [Check one or all latches](#check-status) |
| `ssh-latch close ALIAS` | [Revoke access](#close-a-latch) |
| `agent-ssh ALIAS 'COMMAND'` | [Run a remote command](#run-a-remote-command) |
| `ssh-latch setup opencode ALIAS` | [Configure OpenCode](clients.md#automatic-setup) |
| `ssh-latch teardown opencode ALIAS` | [Remove the OpenCode rules](clients.md#removal) |
| `ssh-latch --help` | Show usage |
| `ssh-latch --version` | Print the version |

## Open a latch

Check the host, port, account and [host key policy](../SECURITY.md#openssh-configuration)
before running `open`. The command authorizes access. OpenSSH may log in
without prompting.

```sh
ssh-latch open dev-server --duration 1h30m
```

`ALIAS` is the exact, case-sensitive name from your SSH configuration.
Set the user and port there.

An alias can contain 1–253 ASCII letters, digits, underscores, dots or
hyphens. The first character must be a letter, digit or underscore.

Each alias has its own connection and deadline, even when two aliases
point to the same host. Only one latch can be open per alias.

### Lifetime and terminal controls

Access lasts **one hour** by default, starting after authentication.
Idle time counts. Use `--duration` for a positive duration in whole
hours, minutes or both: `2h`, `45m`, `1h30m`.

The terminal running `open` shows the destination, expiry time and
activity. For durations over five minutes, it warns when five minutes
remain.

To add 30 minutes to the deadline, type `extend 30m` in that terminal
and press Enter. Only that terminal accepts `extend`. After expiry,
run `open` again.

## Check status

Run `ssh-latch status` to list local latches or `ssh-latch status dev-server`
to check one alias.

Each report shows the state and number of active commands. An `open` latch
also shows its deadline. During `opening` and `closing`, the report shows
`expires -`. The destination may still be unknown during opening.

| Exit code | `status` | `status ALIAS` |
| --- | --- | --- |
| `0` | Complete list, possibly empty | `opening`, `open` or `closing` |
| `1` | — | Confirmed closed |
| `2` | Invalid usage | Invalid usage |
| `3` | Incomplete or unavailable list | Could not verify the state |

If `status` exits with `3`, access may still be active even if the
command printed a report. See [Unverified state](#unverified-state).

## Close a latch

Press `Ctrl+C` in the terminal running `open`, or use another terminal:

```sh
ssh-latch close dev-server
```

You can close a latch during authentication or while commands are running.
Closing disconnects active sessions. Remote jobs may continue.

`close` also succeeds if it can confirm the latch is already closed.

The latch closes when you press `Ctrl+Z`, terminal input ends or
OpenSSH detects a lost connection.

## Run a remote command

Pass the command as one nonempty argument of at most 64 KiB. Single
quotes keep the local shell from expanding variables or interpreting
`&&` and pipes.

```sh
agent-ssh dev-server 'pwd'
agent-ssh dev-server 'cd ~/project && git status --short'
printf 'one\ntwo\n' | agent-ssh dev-server 'wc -l'
```

Each command starts a new remote shell. To change directories, include
`cd` in the same argument as the command.

Up to four commands can run at once per latch. A fifth returns
`busy (4/4); command not sent` immediately. Interrupting `agent-ssh`
disconnects only that session.

`agent-ssh` forwards standard input and keeps standard output and standard
error separate. When capturing both streams, read them concurrently.
A blocked reader can delay exit even after disconnection.

### Results and recovery

`agent-ssh` returns the remote exit code. For a value above `255`, it
prints the full value and exits with `255`.

| Message from `agent-ssh` | Exit code | Meaning |
| --- | --- | --- |
| `Usage:` | `2` | Invalid alias, argument count or command length |
| `command not sent` | `255` | The request failed before execution |
| `remote outcome unknown` | `255` | The command may have run |
| `incomplete output` | `255` | The remote exit status is known; output may be missing |

`agent-ssh` never retries. After an interruption, check for running jobs
and inspect any changes before repeating the command.

A remote program can also exit with `2` or `255` and print messages
that look like errors from `agent-ssh`.

## Operator exit codes

`open`, `close`, `setup` and `teardown` return `0` on success, `1` on
failure and `2` for invalid usage. Normal expiry counts as success.
[`status` has its own exit codes](#check-status).

`setup` and `teardown` require a foreground terminal and all latches
closed. They return `0` if nothing needs changing and `1` if you cancel.

## Installation directory

The default is `~/.local/bin`. Use an absolute path without symlinks.
You must own the directory, and only you may write to it.
Parent directories must belong to you or root. Shared writable
directories must have the sticky bit set.

```sh
make install BINDIR="$HOME/bin"
```

Use the same `BINDIR` for updates and removal. Before uninstalling,
[remove client permissions](clients.md#removal).

`make uninstall` removes the verified commands, installation receipt and
inactive alias data. It leaves the runtime directories and shared
maintenance lock in place.

## Troubleshooting

### Command not found or wrong executable

Run `command -v ssh-latch` and `command -v agent-ssh`. Both should point
to the [installation directory](#installation-directory). `agent-ssh`
should be a symlink to `ssh-latch` beside it. If the commands work in
your terminal, check the agent's `PATH`.

### Opening fails

| Message | What to check |
| --- | --- |
| `open requires a foreground terminal` | Run `open` interactively in its own terminal. |
| `already open or unavailable` | Run `ssh-latch status dev-server` before trying again. |
| `unsupported SSH setting` | Check the alias against the [OpenSSH requirements](../SECURITY.md#openssh-configuration). |

For login failures, read the OpenSSH error in the terminal running
`open`. Check the user and identity file. Verify any changed host key
independently.

### Closed or unavailable

Wait for `OPEN` and check the spelling and case of the alias. If the
latch is open, make sure both commands use the same installation, local
account and `HOME`. If only the agent fails, check its
[permissions](clients.md#verify-permissions).

### Unverified state

1. Press `Ctrl+C` in the terminal running `open`. If that terminal is
   unavailable, run `ssh-latch close dev-server`.
2. Run `ssh-latch status dev-server`. Exit code `1` confirms closure.
3. Until you can confirm closure, assume access is still active.

Check [directory ownership and permissions](../SECURITY.md#directory-permissions).
After a crash, `status` cleans up sockets it can verify are stale. Leave
locks and sockets in place and avoid killing processes by name.

### Installation conflict or interrupted upgrade

If the installer reports `PATH resolves ssh-latch elsewhere` or
`PATH resolves agent-ssh elsewhere`, [check both command paths](#command-not-found-or-wrong-executable).
Correct `PATH` or `BINDIR` before retrying.

Close all latches and let any other installation finish. Retry an
interrupted update with the original `BINDIR`.

The installer checks `ssh-latch` against `.ssh-latch-receipt` and
verifies the `agent-ssh` symlink. If verification fails, inspect all three
files. Preserve unrelated or modified files. An interrupted first install
or removal may require manual recovery.
