"""Run the drill against a real PostgreSQL archive recovery.

CNPG recovers in an init container, stops that server and starts it again in
the main container. The fake kubectl does the same with a local server, so the
drill queries a server in the state that it has in the cluster.
"""

import os
from pathlib import Path
import shutil
import socket
import subprocess

import pytest

DRILL = Path(__file__).parent / "drill"
DATABASES = [
    "factory_discord_hindsight",
    "factory_hindsight",
    "factory_v2",
    "itsaplan",
    "postgres",
]
# PostgreSQL refuses to run as root, and CI runs tests as root.
UNPRIVILEGED = {"user": "nobody"} if os.getuid() == 0 else {}

LIB = r"""
set -eu
pg() { "$PG_BIN/pg_ctl" -w -s -D "$WORK/$1" -l "$WORK/$1.log" "$2"; }
sql() { "$PG_BIN/psql" -XAt -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$PORT" -U postgres "$@"; }
"""

ARCHIVE = r"""
"$PG_BIN/initdb" -D "$WORK/primary" -U postgres --no-locale -E UTF8 -L "$SHARE" -k > "$WORK/initdb.log"
cat >> "$WORK/primary/postgresql.auto.conf" <<CONF
listen_addresses = '127.0.0.1'
unix_socket_directories = ''
port = $PORT
fsync = off
autovacuum = off
archive_mode = on
archive_command = 'cp %p $WORK/archive/%f'
CONF
pg primary start
for table in itsaplan:user factory_hindsight:memory_units factory_discord_hindsight:memory_units factory_v2:other; do
	sql -d postgres -c "CREATE DATABASE ${table%:*}"
	sql -d "${table%:*}" -c "CREATE TABLE public.\"${table#*:}\" AS SELECT 1 AS id"
done
page=$(sql -d factory_v2 -c "SELECT pg_relation_filepath('other')")
pg primary stop
cp -R "$WORK/primary" "$WORK/base"
if [ -n "$DAMAGE" ]; then
	printf damaged | dd of="$WORK/base/$page" bs=1 seek=4096 conv=notrunc 2> /dev/null
fi
pg primary start
sql -d itsaplan -c 'CREATE TABLE after_base ()'
pg primary stop
"""

KUBECTL = r"""
echo "$*" >> "$WORK/calls"
case "$1" in
apply) cat > /dev/null ;;
create)
	target=$(cat "$3" | sed -n 's/.*targetTime: "\(.*\)"/\1/p')
	cp -R "$WORK/base" "$WORK/scratch"
	touch "$WORK/scratch/recovery.signal"
	{
		echo "archive_mode = off"
		echo "restore_command = 'cp $WORK/archive/%f %p'"
		if [ -n "$target" ]; then
			# Move the target instead of the clock: the archive ends now, and
			# the drill must see an archive that ended ARCHIVE_AGE hours ago.
			at=$(($(date -u -d "$target" +%s) + ARCHIVE_AGE * 3600))
			echo "recovery_target_time = '$(date -u -d "@$at" '+%F %T+00')'"
			echo "recovery_target_action = 'promote'"
		fi
	} >> "$WORK/scratch/postgresql.auto.conf"
	pg scratch start || exit 0
	until [ "$(sql -d postgres -c 'SELECT pg_is_in_recovery()')" = f ]; do
		pg scratch status > /dev/null || exit 0
		sleep 0.1
	done
	pg scratch stop
	pg scratch start
	touch "$WORK/ready"
	;;
get)
	if [ -e "$WORK/ready" ]; then
		echo 'Cluster in healthy state'
	else
		echo 'Cluster is unrecoverable and needs manual intervention'
	fi
	;;
logs)
	# Without --previous, kubectl prints the log of the next try.
	case "$*" in *' --previous '*) cat "$WORK/scratch.log" ;; esac
	;;
exec)
	tool=$6
	shift 6
	"$PG_BIN/$tool" -h 127.0.0.1 -p "$PORT" "$@"
	;;
esac
"""


@pytest.fixture
def cluster(tmp_path, request):
    postgres = next(Path(os.environ["TEST_SRCDIR"]).glob("*postgres_test"))
    work = tmp_path / "work"
    for path in (work, work / "archive", work / "bin"):
        path.mkdir()
    share = tmp_path / "share"
    shutil.copytree(postgres / "usr/share/postgresql/16", share)
    # Some OCI layers omit these templates, and initdb needs them.
    for name, content in {
        "postgresql.conf.sample": "",
        "pg_hba.conf.sample": "host all all 127.0.0.1/32 trust\n",
        "pg_ident.conf.sample": "",
    }.items():
        if not (share / name).exists():
            (share / name).write_text(content)
    kubectl = work / "bin/kubectl"
    kubectl.write_text("#!/bin/sh" + LIB + KUBECTL)
    kubectl.chmod(0o755)
    if UNPRIVILEGED:
        for path in (work, work / "archive"):
            shutil.chown(path, "nobody")
        for parent in (tmp_path, *tmp_path.parents):
            parent.chmod(parent.stat().st_mode | 0o111)
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        port = probe.getsockname()[1]
    env = dict(
        os.environ,
        PATH=f"{work / 'bin'}:{os.environ['PATH']}",
        WORK=str(work),
        SHARE=str(share),
        PORT=str(port),
        PG_BIN=str(postgres / "usr/lib/postgresql/16/bin"),
        BUCKET="example-bucket",
        ARCHIVE_SCHEME="scheme",
    )

    def sh(*command, **extra):
        return subprocess.run(
            ["sh", *command],
            env=env | extra,
            cwd=work,
            capture_output=True,
            text=True,
            timeout=120,
            **UNPRIVILEGED,
        )

    damage = getattr(request, "param", "")
    archive = sh("-c", LIB + ARCHIVE, DAMAGE=damage)
    assert archive.returncode == 0, archive.stdout + archive.stderr
    yield work, sh
    sh("-c", LIB + "for d in primary scratch; do pg $d stop || true; done")


@pytest.mark.parametrize("archive_age,success", [(23, True), (25, False)])
def test_drill_accepts_only_a_fresh_archive(cluster, archive_age, success):
    work, sh = cluster
    drill = sh(DRILL / "drill.sh", ARCHIVE_AGE=str(archive_age))
    output = drill.stdout + drill.stderr
    assert (drill.returncode == 0) == success, output
    assert (
        "recovery ended before configured recovery target was reached" in output
    ) != success, output
    calls = (work / "calls").read_text().splitlines()
    dumped = [call.split(" -d ")[1].split()[0] for call in calls if "pg_dump" in call]
    assert sorted(dumped) == (DATABASES if success else [])


@pytest.mark.parametrize("cluster", ["damaged"], indirect=True)
def test_drill_reads_every_page(cluster):
    _, sh = cluster
    drill = sh(DRILL / "drill.sh", ARCHIVE_AGE="1")
    assert drill.returncode != 0
    assert "invalid page in block 0 of relation" in drill.stderr
