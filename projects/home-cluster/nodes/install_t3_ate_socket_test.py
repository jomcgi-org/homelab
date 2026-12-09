#!/usr/bin/env python3
"""Exercise install-t3-ate-socket.sh with an isolated group database, tmpfiles and systemctl."""

import os
import shlex
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory

INSTALLER = Path(__file__).with_name("install-t3-ate-socket.sh").resolve()

COMMAND = """import os
import sys
from pathlib import Path

command = Path(sys.argv[1]).name
args = sys.argv[2:]
directory = Path(os.environ["T3_ATE_INSTALL_TEST_DIR"])
groups = directory / "groups"
entry = "t3-relay:x:65532:"

if command == "id" and args == ["-u"]:
    print(0)
elif command == "getent" and args == ["passwd"]:
    print((directory / "passwd").read_text(), end="")
elif command == "getent" and args[0] == "group":
    rows = groups.read_text().splitlines()
    if len(args) == 2:
        rows = [row for row in rows if row.split(":")[0] == args[1]]
        if not rows:
            sys.exit(2)
    print("\\n".join(rows))
elif command == "groupadd" and args == ["--system", "--gid", "65532", "t3-relay"]:
    if any(row.split(":")[2] == "65532" for row in groups.read_text().splitlines()):
        sys.exit(4)
    with groups.open("a") as stream:
        stream.write(entry + "\\n")
elif command == "install" and args[:2] == ["-m", "0644"]:
    dest = args[-1]
    if dest == "/etc/systemd/system/":
        socket_lines = Path(args[2]).read_text().splitlines()
        service_lines = Path(args[3]).read_text().splitlines()
        assert "ListenStream=/run/t3-ate-client/bridge.sock" in socket_lines
        assert "SocketUser=jomcgi" in socket_lines
        assert "SocketGroup=jomcgi" in socket_lines
        assert "SocketMode=0600" in socket_lines
        assert "DirectoryMode=0755" in socket_lines
        assert "RemoveOnStop=yes" in socket_lines
        assert "ExecStart=/lib/systemd/systemd-socket-proxyd /run/t3-ate-bridge/bridge.sock" in service_lines
        assert "DynamicUser=yes" in service_lines
        assert "SupplementaryGroups=t3-relay" in service_lines
        assert "RestrictAddressFamilies=AF_UNIX" in service_lines
        assert "IPAddressDeny=any" in service_lines
        assert args[3] == str(Path(args[2]).with_suffix(".service"))
    elif dest == "/etc/tmpfiles.d/":
        conf_lines = Path(args[2]).read_text().splitlines()
        assert "d /run/t3-ate-bridge 0770 root t3-relay -" in conf_lines
        with (directory / "tmpfiles-installed").open("a") as stream:
            stream.write("installed\\n")
    else:
        sys.exit(f"unexpected install dest: {args}")
elif command == "systemctl" and args == ["daemon-reload"]:
    pass
elif command == "systemd-tmpfiles" and args == ["--create", "/etc/tmpfiles.d/t3-ate-bridge.conf"]:
    assert entry in groups.read_text().splitlines(), "tmpfiles created before group creation"
    assert (directory / "tmpfiles-installed").exists(), "tmpfiles created before conf install"
    with (directory / "tmpfiles-created").open("a") as stream:
        stream.write("created\\n")
elif command == "systemctl" and args == ["enable", "--now", "t3-ate-bridge.socket"]:
    assert entry in groups.read_text().splitlines(), "socket enabled before group creation"
    assert (directory / "tmpfiles-created").exists(), "socket enabled before tmpfiles creation"
    with (directory / "socket-starts").open("a") as stream:
        stream.write("start\\n")
else:
    sys.exit(f"unexpected command: {command} {args}")
"""


def test_t3_ate_socket_installer():
    with TemporaryDirectory(prefix="t3-ate-socket-test-") as tmp:
        directory = Path(tmp)
        commands = directory / "commands"
        commands.mkdir()
        fixture_py = directory / "fixture.py"
        fixture_py.write_text(COMMAND)
        fixture = commands / "fixture"
        fixture.write_text(
            f'#!/bin/sh\nexec {shlex.quote(sys.executable)} {shlex.quote(str(fixture_py))} "$0" "$@"\n'
        )
        fixture.chmod(0o700)
        for command in (
            "id",
            "hostname",
            "getent",
            "groupadd",
            "install",
            "systemctl",
            "systemd-tmpfiles",
        ):
            (commands / command).symlink_to(fixture)

        def run(mode, groups="", passwd="", starts=0, succeeds=True, agent_pool=False):
            (directory / "groups").write_text(groups)
            (directory / "passwd").write_text(passwd)
            agent_pool_cfg = directory / "50-agent-pool.yaml"
            if agent_pool:
                agent_pool_cfg.write_text(
                    "node-label:\n  - factory.jomcgi.dev/agents=true\n"
                )
            else:
                agent_pool_cfg.unlink(missing_ok=True)
            for name in ("socket-starts", "tmpfiles-installed", "tmpfiles-created"):
                (directory / name).unlink(missing_ok=True)
            result = subprocess.run(
                ["bash", str(INSTALLER), mode],
                env={
                    **os.environ,
                    "PATH": f"{commands}:{os.environ['PATH']}",
                    "T3_ATE_INSTALL_TEST_DIR": tmp,
                    "K3S_AGENT_POOL_CONFIG": str(agent_pool_cfg),
                },
                capture_output=True,
                text=True,
                timeout=10,
            )
            assert (result.returncode == 0) == succeeds, result.stderr
            log = directory / "socket-starts"
            assert (len(log.read_text().splitlines()) if log.exists() else 0) == starts
            tmpfiles_log = directory / "tmpfiles-created"
            assert (
                len(tmpfiles_log.read_text().splitlines())
                if tmpfiles_log.exists()
                else 0
            ) == starts
            return (directory / "groups").read_text()

        assert run("--stage", agent_pool=True, succeeds=False) == ""
        assert run("--stage") == ""
        assert (directory / "tmpfiles-installed").exists()
        created = run("--activate", starts=1)
        assert created == "t3-relay:x:65532:\n"
        assert run("--activate", groups=created, starts=1) == created
        active = created + "t3-ate-bridge:x:62940:\n"
        assert run("--activate", groups=active, starts=1) == active
        for groups in (
            "other:x:65532:\n",
            "t3-relay:x:444:\n",
            "t3-relay:x:65532:host-user\n",
            created + "alias:x:65532:\n",
        ):
            assert run("--activate", groups=groups, succeeds=False) == groups
        assert (
            run(
                "--activate",
                passwd="host-user:x:4321:65532::/tmp:/bin/sh\n",
                succeeds=False,
            )
            == ""
        )


if __name__ == "__main__":
    test_t3_ate_socket_installer()
