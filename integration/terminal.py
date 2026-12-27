"""Run the CLI in a controlling terminal against the loopback fixture."""
import atexit
import os
import pty
import select
import signal
import socket
import struct
import subprocess
import tempfile
import termios
import time
from pathlib import Path


home = Path(os.environ["HOME"])
operator = home / "ssh-latch"
agent = home / "agent-ssh"


def run(*args, code=0, data=b""):
    p = subprocess.run(args, input=data, capture_output=True, timeout=10)
    assert p.returncode == code, (args, p.returncode, p.stdout[:256], p.stderr)
    return p


class Terminal:
    def __init__(self, *args, shell=False):
        self.pid, self.fd = pty.fork()
        if not self.pid:
            if shell:
                # Keep the controlling session alive when the broker dies.
                child = os.fork()
                if child:
                    _, status = os.waitpid(child, 0)
                    if os.waitstatus_to_exitcode(status) != -signal.SIGKILL:
                        os._exit(1)
                    until = time.monotonic() + 3
                    while not termios.tcgetattr(0)[3] & termios.ECHO:
                        if time.monotonic() >= until:
                            os._exit(2)
                        select.select([], [], [], 0.01)
                    os._exit(0)
            os.execv(operator, [str(operator), *args])
        self.output = b""

    def expect(self, text):
        until = time.monotonic() + 8
        while text not in self.output:
            wait = until - time.monotonic()
            assert wait > 0 and select.select([self.fd], [], [], wait)[0], self.output
            try:
                chunk = os.read(self.fd, 4096)
            except OSError:
                chunk = b""
            assert chunk, (text, self.output)
            self.output += chunk
        assert b"marker" not in self.output and b"DATA RACE" not in self.output

    def finish(self, code=0, check_echo=False):
        until = time.monotonic() + 6
        while time.monotonic() < until:
            pid, status = os.waitpid(self.pid, os.WNOHANG)
            if pid:
                if check_echo:
                    assert termios.tcgetattr(self.fd)[3] & termios.ECHO, "echo still off"
                if self.fd is not None:
                    os.close(self.fd)
                assert os.waitstatus_to_exitcode(status) == code, (status, self.output)
                return
            if select.select([] if self.fd is None else [self.fd], [], [], 0.02)[0]:
                try:
                    self.output += os.read(self.fd, 4096)
                except OSError:
                    pass
        raise AssertionError(("process failed to stop", self.output))


def start(*args):
    term = Terminal(*(args or ("open", "test-host")))
    term.expect(b"Ctrl+C")
    return term


def children(term):
    pids = run("pgrep", "-P", str(term.pid)).stdout.split()
    assert len(pids) == 2, pids
    guard, master = sorted(map(int, pids), key=lambda p: os.getpgid(p) != p)
    assert os.getpgid(master) == guard
    return guard, master


def personal():
    # Bind the configured ${HOME}/personal socket by its short name from HOME.
    ssh = ["/usr/bin/ssh", "-F", os.environ["LATCH_FIXTURE_CONFIG"], "-S", "personal",
           "-oControlPersist=no", "-oClearAllForwardings=yes", "-oForwardAgent=no",
           "-oLogLevel=ERROR", "-oLogVerbose=none"]
    master = subprocess.Popen([*ssh, "-M", "-N", "test-host"], stdin=subprocess.DEVNULL)
    atexit.register(master.terminate)
    until = time.monotonic() + 5
    while not Path("personal").exists():
        assert master.poll() is None and time.monotonic() < until
        select.select([], [], [], 0.01)
    return master, ssh


def waiting(command="wait"):
    p = subprocess.Popen([agent, "test-host", command], stdin=subprocess.PIPE,
                         stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    expected = b"partial\n" if command == "disconnect" else b"ready\n"
    until = time.monotonic() + 5
    while expected:
        left = until - time.monotonic()
        assert left > 0 and select.select([p.stdout], [], [], left)[0], "missing remote output"
        data = os.read(p.stdout.fileno(), len(expected))
        assert data and expected.startswith(data), data
        expected = expected[len(data):]
    return p


def interrupted(p, timeout=5):
    p.wait(timeout=timeout)
    out, err = p.communicate(timeout=2)
    assert not out and b"outcome unknown" in err and p.returncode == 255, (out, err)


def stopped(master):
    until = time.monotonic() + 5
    while True:
        try:
            os.kill(master, 0)
        except ProcessLookupError:
            return
        assert time.monotonic() < until, "master survived closure"
        select.select([], [], [], 0.02)


def pending_request(master):
    os.kill(master, signal.SIGSTOP)
    pending = subprocess.Popen([agent, "test-host", "abandoned"], stdin=subprocess.DEVNULL,
                               stderr=subprocess.PIPE)
    until = time.monotonic() + 2
    while b"1/4 active" not in run(operator, "status", "test-host").stdout:
        assert time.monotonic() < until
    return pending


def interruptions():
    session, ssh = personal()
    for victim in ("network", "guard", "ssh", "broker", "terminal"):
        term = start()
        guard, master = children(term)
        worker = waiting()
        if victim == "network":
            dropped = waiting("disconnect")
            dropped.stdin.write(b"x")
            dropped.stdin.flush()
            interrupted(dropped)
        elif victim == "terminal":
            os.close(term.fd)
            term.fd = None
        else:
            os.kill({"guard": guard, "ssh": master, "broker": term.pid}[victim], signal.SIGKILL)
        interrupted(worker)
        term.finish({"broker": -signal.SIGKILL, "terminal": 0}.get(victim, 1))
        stopped(master)
        assert b"not sent" in run(agent, "test-host", "whoami", code=255).stderr
        run(operator, "status", "test-host", code=1)
    assert run(*ssh, "test-host", "whoami").stdout == b"dev\n"
    session.terminate()
    session.wait(timeout=4)
    idle = start("short-window")
    _, master = children(idle)
    idle.expect(b"expired")
    idle.finish()
    stopped(master)
    run(operator, "status", "test-host", code=1)
    term = start("short-window")
    _, master = children(term)
    pending = pending_request(master)
    term.expect(b"expired")
    term.finish()
    stopped(master)
    term = start()
    assert b"not sent" in pending.communicate(timeout=3)[1] and pending.returncode == 255
    assert run(agent, "test-host", "whoami").stdout == b"dev\n"
    run(operator, "close", "test-host")
    term.finish()


def incomplete_runtime():
    root = home / ".local/run/ssh-latch"
    run(operator, "status", "test-host", code=1)
    run(operator, "close", "test-host")
    term = start()
    try:
        orphan = root / "agent" / ("0" * 24)
        orphan.touch()
        report = run(operator, "status", code=3)
        assert b"test-host" in report.stdout and b"cannot verify" in report.stderr
        orphan.unlink()

        path = root / "operator"
        path.rename("held")
        try:
            for args in [("status",), ("status", "test-host"), ("close", "test-host")]:
                result = run(operator, *args, code=1 if args[0] == "close" else 3)
                assert b"cannot verify" in result.stderr
            assert run(agent, "test-host", "whoami").stdout == b"dev\n"
        finally:
            Path("held").rename(path)

        lock, = (p for p in root.glob("*.lock") if p.name != "install.lock")
        lock.rename("held")
        try:
            for args in [("status",), ("status", "test-host")]:
                report = run(operator, *args).stdout.split()
                assert report[0] == b"test-host" and report[2] == b"open", report
            assert b"Closed test-host" in run(operator, "close", "test-host").stdout
            assert b"not sent" in run(agent, "test-host", "whoami", code=255).stderr
            assert not lock.exists()
        finally:
            Path("held").rename(lock)
    except BaseException:
        os.write(term.fd, b"\x03")
        term.finish()
        raise
    term.finish()
    run(operator, "status", "test-host", code=1)

    for name, action in [("agent", "missing"), ("master", "missing"),
                         ("agent", "replace"), ("master", "replace"),
                         ("master", "signal"), ("master", "disconnect")]:
        term = start()
        _, master = children(term)
        if action == "disconnect":
            dropped = waiting("disconnect")
        path = root / name
        replace = action != "missing"
        if replace:
            socket_path, = (path.iterdir() if name == "agent" else path.glob("*/*/c"))
            replacement = home / f"{name}-{action}"
            marker = replacement / socket_path.relative_to(path)
            marker.parent.mkdir(mode=0o700, parents=True)
            marker.write_text("unrelated")
        path.rename("held")
        try:
            if replace:
                path.symlink_to(replacement)
            for args in [("status",), ("status", "test-host")]:
                report = run(operator, *args, code=3)
                assert b"test-host" in report.stdout and b"cannot verify" in report.stderr
            if action == "signal":
                os.kill(master, signal.SIGTERM)
                term.finish(1)
            elif action == "disconnect":
                dropped.stdin.write(b"x")
                dropped.stdin.flush()
                interrupted(dropped)
                term.finish(1)
            else:
                assert b"Closed test-host" in run(operator, "close", "test-host").stdout
                term.finish()
            stopped(master)
            if replace:
                assert marker.read_text() == "unrelated"
            run(operator, "close", "test-host", code=1)
        finally:
            if path.is_symlink():
                path.unlink()
            Path("held").rename(path)
        run(agent, "test-host", "whoami", code=255)
        run(operator, "status", "test-host", code=1)


os.chdir(home)
if os.environ.get("SSH_LATCH_TEST_RUNTIME") == "1":
    incomplete_runtime()
    raise SystemExit
if os.environ.get("SSH_LATCH_TEST_INTERRUPTION") == "1":
    interruptions()
    raise SystemExit
if os.environ.get("SSH_LATCH_TEST_KEEPALIVE") == "1":
    term = start()
    worker = waiting()
    before = time.monotonic()
    interrupted(worker, timeout=75)
    assert 40 < time.monotonic() - before < 75
    term.finish(1)
    run(agent, "test-host", "whoami", code=255)
    raise SystemExit
if os.environ.get("SSH_LATCH_TEST_OPENCODE") == "1":
    import opencode
    opencode.test(home, agent, operator, start, run, Terminal)
    raise SystemExit
session, ssh = personal()
assert b"not sent" in run(agent, "test-host", "echo marker", code=255).stderr
os.mkfifo("blocker")
inspection = Terminal("open", "inspect")
until = time.monotonic() + 5
while True:
    tree = subprocess.run(["pgrep", "-P", str(inspection.pid)], capture_output=True)
    if len(tree.stdout.split()) == 2:
        child = subprocess.run(["pgrep", "-P", ",".join(tree.stdout.decode().split())],
                               capture_output=True)
        if child.stdout:
            helper = int(child.stdout)
            break
    assert time.monotonic() < until, "configuration helper never started"
run(operator, "close", "inspect")
inspection.finish()
while True:
    try:
        os.kill(helper, 0)
    except ProcessLookupError:
        break
    assert time.monotonic() < until, "configuration helper survived"
    select.select([], [], [], 0.01)
os.unlink("blocker")
for action in ("close", "suspend", "ssh", "guard", "broker"):
    prompt = Terminal("open", "prompt", shell=action == "broker")
    prompt.expect(b"password:")
    assert b"opening" in run(operator, "status", "prompt").stdout
    run(agent, "prompt", "echo marker", code=255)
    if action == "close":
        run(operator, "close", "prompt")
    elif action == "suspend":
        os.write(prompt.fd, b"\x1a")
    elif action == "broker":
        os.kill(int(run("pgrep", "-P", str(prompt.pid)).stdout), signal.SIGKILL)
    else:
        guard, master = children(prompt)
        os.kill(guard if action == "guard" else master, signal.SIGKILL)
    prompt.finish(0 if action in ("close", "broker") else 1, check_echo=True)
    run(operator, "status", "prompt", code=1)
term = start()
with socket.socket(socket.AF_UNIX) as incompatible:
    incompatible.settimeout(3)
    incompatible.connect(str(next(Path(".local/run/ssh-latch/agent").iterdir())))
    incompatible.sendall(struct.pack(">BI", 2, 11) + b"ssh-latch/1")
    assert incompatible.recv(1) == b""
_, master = children(term)
os.kill(master, signal.SIGSTOP)
abandoned = subprocess.Popen([agent, "test-host", "abandoned"], stdin=subprocess.DEVNULL)
until = time.monotonic() + 2
while b"1/4 active" not in run(operator, "status", "test-host").stdout:
    assert time.monotonic() < until
abandoned.kill()
abandoned.wait()
os.kill(master, signal.SIGCONT)
while b"0/4 active" not in run(operator, "status", "test-host").stdout:
    assert time.monotonic() < until
assert b"open" in run(operator, "status", "test-host").stdout
assert b"test-host" in run(operator, "status").stdout
run(agent, "-o", "echo marker", code=2)
run(agent, "test-host", "echo", "marker", code=2)
run(operator, "open", "test-host", "--duration", "0m", code=2)
second = Terminal("open", "other", "--duration", "10m")
second.expect(b"Ctrl+C")
assert b"alternate@" in second.output
assert run(agent, "other", "whoami").stdout == b"alternate\n"
assert run(agent, "test-host", "whoami").stdout == b"dev\n"
assert len(run(operator, "status").stdout.splitlines()) == 2
run(operator, "close", "other")
second.finish()
duplicate = Terminal("open", "test-host")
duplicate.expect(b"already open")
duplicate.finish(1)
os.write(term.fd, b"extend 30m\n")
term.expect(b"Extended until")
assert run(agent, "test-host", "echo marker").stdout == b"marker\n"
assert run(agent, "test-host", "exit 255", code=255).stderr == b"remote error\n"
assert b"not sent" in run(agent, "other", "echo marker", code=255).stderr
assert b"unknown" in run(agent, "test-host", "lost", code=255).stderr
data = bytes(range(256)) * 4096
assert run(agent, "test-host", "cat", data=data).stdout == data
assert run(agent, "test-host", "echo marker", data=data).stdout == b"marker\n"
p = subprocess.Popen([agent, "test-host", "stream"], stdin=subprocess.DEVNULL,
                     stdout=subprocess.PIPE, stderr=subprocess.PIPE)
assert p.stdout.read(1) == b"y"
p.stdout.close()
assert p.wait(timeout=4) == 255
p = subprocess.Popen([agent, "test-host", "split"], stdin=subprocess.DEVNULL,
                     stdout=subprocess.PIPE, stderr=subprocess.PIPE)
assert select.select([p.stderr], [], [], 4)[0], "stderr blocked behind stdout"
assert p.stderr.readline() == b"ready\n"
assert p.communicate(timeout=4)[0] == b"x" * (256 << 10) and p.returncode == 0
p = subprocess.Popen([agent, "test-host", "delayed"], stdin=subprocess.DEVNULL,
                     stdout=subprocess.PIPE)
assert select.select([p.stdout], [], [], 4)[0] and p.stdout.readline() == b"done\n"
p.kill()
p.wait()
assert run(agent, "test-host", "echo marker").stdout == b"marker\n"
with tempfile.TemporaryFile() as source:
    source.write(data * 16)
    source.seek(0)
    p = subprocess.Popen([agent, "test-host", "block"], stdin=source)
    until = time.monotonic() + 5
    while source.tell() < 1024 * 1024:
        assert time.monotonic() < until, "input never reached the channel"
        select.select([], [], [], 0.01)
    p.kill()
    p.wait()
    while b"0/4 active" not in run(operator, "status", "test-host").stdout:
        assert time.monotonic() < until, "blocked input prevented cancellation"
pending = [
    subprocess.Popen([agent, "test-host", "block"], stdin=subprocess.DEVNULL,
                     stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    for _ in range(4)
]
term.expect(b"4/4 active")
assert b"busy" in run(agent, "test-host", "echo marker", code=255).stderr
one = pending.pop()
one.kill()
one.wait()
until = time.monotonic() + 3
while b"3/4 active" not in run(operator, "status", "test-host").stdout:
    assert time.monotonic() < until, "cancelled slot never released"
assert run(agent, "test-host", "echo marker").stdout == b"marker\n"
assert b"remote exit 256" in run(agent, "test-host", "wide", code=255).stderr
assert b"3/4 active" in run(operator, "status", "test-host").stdout
run(operator, "close", "test-host")
term.expect(b"Closed test-host")
term.finish()
for p in pending:
    assert b"unknown" in p.communicate(timeout=5)[1] and p.returncode == 255
run(operator, "status", "test-host", code=1)
run(operator, "close", "test-host")
assert run(*ssh, "test-host", "whoami").stdout == b"dev\n"
session.terminate()
session.wait(timeout=4)
term = start()
session, ssh = personal()
assert run(agent, "test-host", "whoami").stdout == b"dev\n"
os.write(term.fd, b"\x03")
term.expect(b"Closed test-host")
term.finish()
assert run(*ssh, "test-host", "whoami").stdout == b"dev\n"
session.terminate()
session.wait(timeout=4)
term = start("short-window")
busy = subprocess.Popen([agent, "test-host", "block"], stdin=subprocess.DEVNULL,
                        stderr=subprocess.PIPE)
term.expect(b"started")
term.expect(b"expired")
assert b"unknown" in busy.communicate(timeout=3)[1] and busy.returncode == 255
term.finish()
run(agent, "test-host", "echo marker", code=255)

for victim in ("guard", "ssh", "broker", "stalled"):
    term = start()
    guard, master = children(term)
    if victim == "stalled":
        pending = pending_request(master)
        run(operator, "close", "test-host")
        assert b"not sent" in pending.communicate(timeout=3)[1] and pending.returncode == 255
        term.finish()
    else:
        os.kill({"guard": guard, "ssh": master, "broker": term.pid}[victim], signal.SIGKILL)
        term.finish(-signal.SIGKILL if victim == "broker" else 1)
    run(agent, "test-host", "echo marker", code=255)
    stopped(master)
    run(operator, "status", "test-host", code=1)
    run(operator, "close", "test-host")

term = start()
with socket.socket(socket.AF_UNIX) as control:
    control.settimeout(3)
    control.connect(str(next(Path(".local/run/ssh-latch/master").glob("*/*/c"))))
    control.sendall(struct.pack(">III", 8, 1, 4))
    assert control.recv(1024)
    # Deliberately omit the stream descriptors after a mux session request.
    control.sendall(struct.pack(">11I", 41, 0x10000002, 1, 0, 0, 0, 0, 0,
                                0xffffffff, 0, 1) + b"x")
    run(operator, "close", "test-host")
term.finish()
