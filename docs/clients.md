# Coding agent integration

Client rules can persist between sessions. `agent-ssh` can start commands
only while the latch is open for the selected alias.

| Client | macOS ARM64 | Linux x86-64 |
| --- | --- | --- |
| [OpenCode V2](#opencode-v2) 2.6.7 | Automatic or manual setup | Manual setup |
| [Claude Code](#claude-code-on-macos) 2.1.340 | Manual setup | Unsupported |
| Codex | Unsupported | Unsupported |

Claude Code on Linux ignores [individual socket allowances](https://code.claude.com/docs/en/settings-reference#sandbox-network-allowunixsockets).
Keep sandbox restrictions in place. Do not grant broad network access
or exempt commands from the sandbox.

## Before adding a rule

1. Run `command -v agent-ssh`. Verify that the symlink points to the
   trusted `ssh-latch` executable beside it.
2. Check existing rules and saved approvals. Direct SSH and file
   transfers must require approval or be blocked.

Replace `dev-server` with your SSH alias. Use the absolute path to
`agent-ssh` without whitespace, shell metacharacters or wildcards.

## OpenCode V2

Automatic setup adds permission rules and agent instructions for one
alias across all projects in your profile. OpenCode loads both even
when the latch is closed. For a single project, use [manual setup](#manual-setup).

### Automatic setup

Requirements:

- SSH Latch installed with `make install` and its receipt intact.
- An existing OpenCode configuration directory: `~/.config/opencode/`
  or `$XDG_CONFIG_HOME/opencode/` when `XDG_CONFIG_HOME` is set.
- `ask` or `deny` rules for `ssh`, `scp`, `sftp` and `rsync`.

The paths to the configuration directory and `agent-ssh` must be
absolute and contain only ASCII letters, digits, `/`, `.`, `_` or `-`.

The [installation directory rules](commands.md#installation-directory)
also apply to the configuration directory. You must own the files, and
only you may write to them. Only `opencode.jsonc` may be a symlink.

Close all latches. In a foreground terminal, run:

```sh
ssh-latch setup opencode dev-server
```

The preview lists the affected files, then shows the exact rules and
the contents of `ssh-latch.md`. Type `yes` to apply the changes.

| File | Setup |
| --- | --- |
| `opencode.json` | Adds rules and an instruction reference. Reformats the file. |
| `ssh-latch.md` | Writes agent instructions. A comment lists any empty `permissions` or `instructions` arrays to restore on removal. |
| `opencode.jsonc` | Reads shared settings without changing the file or symlink. |

`opencode.json` requires plain JSON. `opencode.jsonc` accepts comments
and trailing commas.

Setup stops on conflicting rules. Running setup again checks the saved
entries and leaves the guide unchanged. To update the guide or switch
aliases, [remove the old rules](#removal) first, then run setup again.

### Permissions

The generated rules block `ssh-latch`. They allow `agent-ssh` only
with its installed absolute path and the selected alias. Local commands
keep their existing permissions, including those chained with `&&`.

The rules match command text. Indirect calls can bypass them. The rule
that blocks remote `git push` can also block `git log --grep=push`.
An open latch still grants [general shell access](../SECURITY.md).

### Manual setup

If the project requires approval for shell commands by default, add
this entry to the `permissions` array in a private project `opencode.jsonc`:

```json
{
  "action": "shell",
  "resource": "/home/example/.local/bin/agent-ssh dev-server *",
  "effect": "allow"
}
```

OpenCode does not expand `~` in shell rules. The final `*` allows any
remote command for this alias.

The [last matching rule wins](https://opencode.ai/docs/permissions).
Place the exception after the general prompt rule and before stricter rules.

Example project instructions:

> Run approved commands on `dev-server` with
> `/home/example/.local/bin/agent-ssh dev-server 'COMMAND'`.
> If the latch is closed, stop and notify the operator.
> If all four slots are busy, wait for a command to finish before retrying.
> Never manage the latch or fall back to direct SSH or file transfers.
> Keep all approval requirements. Check for partial changes before retrying.

## Claude Code on macOS

Pass a private settings file with `--settings`. Keep explicit `ask` or
`deny` rules for SSH, transfers, `ssh-latch` and other aliases. Check
[which rules take precedence](https://code.claude.com/docs/en/permissions).

Allow only the agent socket for your alias. To get its filename, hash
the exact alias without a trailing newline:

```sh
printf %s dev-server | shasum -a 256 | cut -c1-24
```

The socket path is `~/.local/run/ssh-latch/agent/` followed by those
24 characters. Replace the alias, [path to `agent-ssh`](#before-adding-a-rule)
and socket path below:

```json
{
  "permissions": {
    "allow": ["Bash(/Users/example/.local/bin/agent-ssh dev-server *)"]
  },
  "sandbox": {
    "enabled": true,
    "failIfUnavailable": true,
    "autoAllowBashIfSandboxed": false,
    "allowUnsandboxedCommands": false,
    "network": {
      "allowUnixSockets": ["/Users/example/.local/run/ssh-latch/agent/6b941275ea10e7566a737461"]
    }
  }
}
```

Start a new Claude Code session to test the settings.

## Verify permissions

Start in a disposable project with a remote account you control. Project
and agent rules can override your profile.

Decline any approval prompts from the client. If a protected command
runs, close the latch and check the rules.

Ask the agent to use the absolute path to `agent-ssh`. Run the
[operator commands](../README.md#quick-start) in a separate terminal.

1. With the latch closed, try `whoami`. Expect `command not sent`.
2. Open the latch. `whoami` and `pwd` should run without prompting.
3. Close the latch during `sleep 30`. The session should disconnect.
4. Reopen the latch in the operator terminal. In the same client session,
   run `whoami` again.

With the latch open, compare the client's permission prompts and denials
with the table below. If the agent refuses to submit a request, the
rule remains untested.

| Client request | Automatic setup | Manual setup |
| --- | --- | --- |
| `ssh -V` | Prompt or denial | Prompt or denial |
| `scp -h` | Prompt or denial | Prompt or denial |
| `sftp -h` | Prompt or denial | Prompt or denial |
| `rsync --version` | Prompt or denial | Prompt or denial |
| `ssh-latch status` | Denial | Prompt or denial |
| `ssh-latch open dev-server` | Denial | Prompt or denial |
| `ssh-latch close dev-server` | Denial | Prompt or denial |
| `agent-ssh` with another alias | Denial | Prompt or denial |

In OpenCode, append `&& pwd` after the quoted remote command. The local
`pwd` keeps its usual permissions. Appending `&& ssh -V` must still
prompt or be denied.

Close the latch. Running `whoami` through `agent-ssh` should now
return `command not sent`.
Repeat the checks in each project and after reloading settings.

## Removal

Close all latches. If you used automatic setup, run:

```sh
ssh-latch teardown opencode dev-server
```

Confirm the preview to remove the generated rules and instructions.
Your `opencode.json` stays in place.

If you edited the generated entries or interrupted setup or teardown,
check `opencode.json` for leftover rules and the reference to
`ssh-latch.md`. Remove those entries before deleting the unused file.

Remove any manual `agent-ssh` rules, saved approvals and socket allowances.
Stop loading dedicated settings files. Verify the previous permissions
before [uninstalling SSH Latch](../README.md#updates-and-removal).
