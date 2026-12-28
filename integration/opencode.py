"""Exercise OpenCode's shell permission checks with scripted local tool calls."""
import hashlib
import json
import os
import select
import shlex
import shutil
import subprocess
import sys
import time
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, HTTPServer


class Provider(BaseHTTPRequestHandler):
    timeout = 5

    def log_message(self, *args):
        pass

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.messages = json.dumps(request["messages"])
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()

        def send(delta, finish=None):
            chunk = {"id": "chatcmpl-test", "object": "chat.completion.chunk",
                     "model": "fixture", "created": 1,
                     "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]}
            self.wfile.write(f"data: {json.dumps(chunk)}\n\n".encode())

        index = sum(m["role"] == "tool" for m in request["messages"])
        if self.server.command is not None:
            args = json.dumps({"command": self.server.command})
            call = {"index": 0, "type": "function", "id": f"call_{index}",
                    "function": {"name": "shell", "arguments": args}}
            send({"role": "assistant", "tool_calls": [call]})
            send({}, "tool_calls")
        else:
            send({"role": "assistant", "content": "done"})
            send({}, "stop")
        self.wfile.write(b"data: [DONE]\n\n")
        self.server.responded = True


def test(home, agent, operator, start, run, terminal):
    cli = shutil.which("opencode")
    assert cli, "OpenCode V2 is required"
    executable = operator.resolve()
    operator.unlink()
    shutil.copy(executable, operator)
    operator.chmod(0o755)
    receipt = home / ".ssh-latch-receipt"
    os.environ["XDG_CONFIG_HOME"] = str(home / "cfg")
    assert shlex.quote(str(home)) == str(home), "use a simple temporary path for shell rules"
    env = dict(os.environ, PATH="/usr/bin:/bin", SHELL="/bin/sh", TMPDIR=str(home),
               XDG_DATA_HOME=str(home / "data"),
               XDG_STATE_HOME=str(home / "state"), XDG_CACHE_HOME=str(home / "cache"),
               OPENCODE_DISABLE_MODELS_FETCH="1", OPENCODE_DISABLE_AUTOUPDATE="1",
               FIXTURE_TOKEN="fixture", HTTP_PROXY="http://127.0.0.1:1",
               HTTPS_PROXY="http://127.0.0.1:1", NO_PROXY="127.0.0.1,localhost")
    project = home / "project"
    project.mkdir()
    who = f"{agent} test-host whoami"

    @contextmanager
    def latch():
        term = start()
        def close():
            nonlocal term
            if term is not None:
                run(operator, "close", "test-host")
                term.finish()
                term = None
        try:
            yield close
        finally:
            close()

    with HTTPServer(("127.0.0.1", 0), Provider) as server:
        server.timeout = 8
        config = {
            "model": "fixture/fixture", "share": "disabled",
            "permissions": [
                {"action": "external_directory", "resource": "*", "effect": "ask"},
                {"action": "shell", "resource": "*", "effect": "ask"},
                {"action": "shell", "resource": f"{agent} test-host *", "effect": "allow"},
            ],
            "providers": {"fixture": {
                "env": ["FIXTURE_TOKEN"],
                "package": "@opencode/ai/providers/openai-compatible",
                "settings": {"baseURL": f"http://127.0.0.1:{server.server_port}/v1"},
                "models": {"fixture": {"capabilities": {"tools": True}}},
            }},
        }
        settings = project / "opencode.json"
        settings.write_text(json.dumps(config))

        @contextmanager
        def session():
            def result(command, output, deny):
                assert select.select([server], [], [], 8)[0], command
                for line in p.stdout:
                    event = json.loads(line)
                    if event["type"] != "tool_use":
                        continue
                    state = event["part"]["state"]
                    assert state["input"]["command"] == command
                    if deny:
                        assert state["status"] == "error" and "Permission denied" in state["error"], state
                        return False
                    if state["status"] == "error":
                        assert "cannot ask the user for permission" in state["error"], state
                        return False
                    assert state["status"] == "completed", state
                    if output is not None:
                        assert output in state["output"], state
                    return True
                raise AssertionError(f"no shell result for {command}")

            def send(command=None, output=None, *, remote=None, interrupt=None, probe=False, deny=False):
                if remote:
                    command = f"{agent} test-host {shlex.quote(remote)}"
                server.command, server.responded = command, False
                server.handle_request()
                assert server.responded, "no provider request"
                if command is not None:
                    if remote:
                        assert select.select([sys.stdin], [], [], 8)[0], command
                        assert sys.stdin.readline() == remote + "\n"
                    if interrupt:
                        interrupt()
                    allowed = result(command, output, deny)
                    if probe:
                        return allowed
                    assert allowed == (output is not None), command

            args = [cli, "run", "--standalone", "--format", "json", "--title",
                    "fixture", "--model", "fixture/fixture", "test"]
            p = subprocess.Popen(args, env=env, cwd=project, stdin=subprocess.DEVNULL,
                                 stdout=subprocess.PIPE)
            try:
                yield send
                send()
                tail, _ = p.communicate(timeout=10)
                assert p.returncode == 0 and b'"tool_use"' not in tail
            finally:
                if p.poll() is None:
                    p.kill()
                    p.wait()

        def lifecycle(send, close):
            send(remote="whoami", output="dev\n")
            send(remote="echo marker", output="marker\n")
            send(remote="block", output="remote outcome unknown", interrupt=close)
            send(who, "command not sent")
            with latch():
                send(remote="whoami", output="dev\n")
                send(remote="echo marker", output="marker\n")
                send("ssh -V")
                send("scp -h")
                send("sftp -h")
                send("rsync --version")
                send(f"{operator} status")
                send(f"{operator} open test-host")
                send(f"{operator} close test-host")
                send(f"{agent} other whoami")
                send(f"{who} && pwd")

        with session() as send:
            send(who, "command not sent")
            with latch() as close:
                lifecycle(send, close)

        def refresh(send, enabled):
            settings.write_text(json.dumps(config))
            until = time.monotonic() + 5
            # Missing command: exercise the exact rule without contacting the broker.
            while send(f"{agent} test-host", "Usage:", probe=True) != enabled:
                assert time.monotonic() < until, "client did not reload permissions"
                time.sleep(0.1)

        with latch() as close, session() as send:
            send(remote="whoami", output="dev\n")
            rule = config["permissions"].pop()
            refresh(send, False)
            send(who)
            config["permissions"].append(rule)
            refresh(send, True)
            lifecycle(send, close)

        # A separate shared profile asks for SSH but permits routine local work.
        del config["permissions"]
        settings.write_text(json.dumps(config))
        directory = home / "cfg/opencode"
        directory.mkdir(parents=True, exist_ok=True)
        personal = directory / "opencode.json"
        personal.write_text('{"share":"disabled"}')
        shared = home / "shared.jsonc"
        shared.write_text("// Shared policy\n" + json.dumps({"permissions": [
            {"action": "shell", "resource": f"{tool} *", "effect": "ask"}
            for tool in ("ssh", "scp", "sftp", "rsync")
        ] + [{"action": "shell", "resource": "git push *", "effect": "deny"}]}))
        (directory / "opencode.jsonc").symlink_to(shared)

        def confirm(action, *, answer=b"yes", change=None, code=0):
            term = terminal(action, "opencode", "test-host")
            term.expect(b"Type yes")
            preview = term.output.replace(b"\r", b"").decode()
            assert str(agent) in preview and "test-host" in preview, preview
            assert "all projects" in preview, preview
            guide_path = directory / "ssh-latch.md"
            if action == "setup":
                assert "while the latch is closed" in preview and "without repeated prompts" in preview
                assert f"Create {guide_path}" in preview
            else:
                assert f"Delete {guide_path}" in preview
            assert str(personal) in preview and "opencode.jsonc unchanged" in preview, preview
            instructions = preview.index("Agent instructions (Markdown")
            assert preview.index("Permission rules") < instructions < preview.index("Type yes")
            assert "Preserve empty arrays" not in preview
            if change:
                personal.write_text(change)
            os.write(term.fd, answer + b"\n")
            term.finish(code)
            return preview

        terminal("setup", "opencode", "test-host").finish(1)
        receipt.write_text("ssh-latch " + hashlib.sha256(operator.read_bytes()).hexdigest() + "\n")
        receipt.chmod(0o600)
        confirm("setup", answer=b"no", code=1)
        assert personal.read_text() == '{"share":"disabled"}'
        confirm("setup", change='{"share":"disabled","model":"fixture/fixture"}', code=1)
        assert "model" in json.loads(personal.read_text())
        assert not (directory / "ssh-latch.md").exists()
        preview = confirm("setup")
        guide = (directory / "ssh-latch.md").read_text()
        rules = preview.split("Permission rules (JSON):\n")[1].split("\n\n")[0]
        assert json.loads(rules) == json.loads(personal.read_text())["permissions"]
        assert guide in preview and f"{agent} test-host 'COMMAND'" in guide
        assert "If all four slots are busy, wait for a command to finish before retrying." in guide
        assert "Never fall back to direct SSH" in guide and "<!--" not in guide
        terminal("setup", "opencode", "test-host").finish()
        terminal("setup", "opencode", "other").finish(1)
        term = terminal("teardown", "opencode", "test-host")
        term.expect(b"Type yes")
        moved = directory.rename(home / "previous")
        directory.mkdir()
        os.write(term.fd, b"yes\n")
        term.finish(1)
        directory.rmdir()
        moved.rename(directory)
        with session() as send:
            send(who, "command not sent")
            assert json.dumps(guide.strip())[1:-1] in server.messages
            assert "Preserve empty arrays" not in server.messages
            with latch():
                terminal("teardown", "opencode", "test-host").finish(1)
                send(remote="whoami", output="dev\n")
                send(remote="echo marker", output="marker\n")
                send(f"{who} && pwd", str(project))
                send("echo ./agent-ssh ok", "./agent-ssh ok")
                send("echo ./ssh-latch status", "./ssh-latch status")
                send(f"{who} && ssh -V")
                send("pwd", str(project))
                send("ssh -V")
                send("scp -h")
                send("sftp -h")
                send("rsync --version")
                for command in ("ssh-latch open test-host", f"{operator} close test-host",
                                "agent-ssh test-host whoami", f"{who} && git push origin main",
                                f"{agent} other whoami", f"{agent} test-host 'git push origin main'",
                                f"{agent} test-host 'git log --grep=push'",
                                "git push origin main"):
                    send(command, deny=True)
        removal = confirm("teardown")
        assert rules in removal and guide in removal, removal
        assert json.loads(personal.read_text()) == {"share": "disabled", "model": "fixture/fixture"}
        assert (directory / "opencode.jsonc").is_symlink()
        assert not (directory / "ssh-latch.md").exists()
        with session() as send:
            send("ssh -V")
            send(f"{agent} other whoami", "command not sent")
            assert f"{agent} test-host 'COMMAND'" not in server.messages
