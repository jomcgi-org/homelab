"""Run node-disk-gc.sh against a fake home and a fake temporary directory."""

import ctypes
import fcntl
import os
import runpy
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

import pytest

SCRIPT = Path(__file__).with_name("node-disk-gc.sh").resolve()
GO_README = "This directory holds cached build artifacts from the Go build system.\n"
DAY = 24 * 3600
PR_SET_DUMPABLE = 4


def age(path, seconds):
    stamp = time.time() - seconds
    os.utime(path, (stamp, stamp), follow_symlinks=False)


def write(path, size=100, old=None):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(b"x" * size)
    if old is not None:
        age(path, old)
    return path


def old_tree(path, hours=48):
    """A directory of read-only files, like a test Postgres data directory."""
    inner = write(path / "base" / "1" / "relfile", old=hours * 3600)
    inner.chmod(0o400)
    age(path / "base" / "1", hours * 3600)
    age(path / "base", hours * 3600)
    age(path, hours * 3600)
    return path


@pytest.fixture
def base(tmp_path_factory):
    """A directory for the fixture. When the runner is root, the test process
    gives up root for good, because the script refuses to run as root and
    reads /proc only for processes of its own user: the real, effective and
    saved user ids must all match."""
    if os.geteuid() != 0:
        yield tmp_path_factory.mktemp("gc")
        return
    path = Path(tempfile.mkdtemp(prefix="gc", dir="/tmp"))
    path.chmod(0o755)
    os.chown(path, 65534, 65534)
    os.setgroups([])
    os.setresgid(65534, 65534, 65534)
    os.setresuid(65534, 65534, 65534)
    # A process that changed its user is not dumpable, so its /proc entries
    # would be closed to the script. Make it dumpable again.
    ctypes.CDLL(None, use_errno=True).prctl(PR_SET_DUMPABLE, 1, 0, 0, 0)
    try:
        yield path
    finally:
        subprocess.run(["chmod", "-R", "u+rwX", str(path)], check=False)
        shutil.rmtree(path, ignore_errors=True)


@pytest.fixture
def node(base):
    tmp_path = base
    home = tmp_path / "home"
    go = home / ".cache" / "go-build"
    bazel = home / ".cache" / "bazel" / "disk_cache"
    tmp = tmp_path / "tmp"
    tmp.mkdir()
    write(go / "README", old=30 * DAY).write_text(GO_README)
    write(go / "trim.txt", old=30 * DAY)
    write(go / "ab" / "old-a", 1000, old=10 * DAY)
    write(go / "ab" / "new-a", 1000, old=1 * DAY)
    write(bazel / "ac" / "ab" / "old", 2000, old=20 * DAY)
    write(bazel / "cas" / "cd" / "old", 2000, old=20 * DAY)
    write(bazel / "cas" / "cd" / "new", 2000, old=1 * DAY)
    write(bazel / "gc" / "lock", 10, old=20 * DAY)
    write(bazel / "other" / "old", 10, old=20 * DAY)
    env = {
        "PATH": os.environ["PATH"],
        "HOME": str(home),
        "GOCACHE": str(go),
        "BAZEL_DISK_CACHE": str(bazel),
        "GC_TMP_DIR": str(tmp),
    }
    return {"home": home, "go": go, "bazel": bazel, "tmp": tmp, "env": env}


def run(node, *args, env=None):
    return subprocess.run(
        ["bash", str(SCRIPT), *args],
        env=env or node["env"],
        capture_output=True,
        text=True,
        check=False,
    )


def files(root):
    return {str(p.relative_to(root)) for p in root.rglob("*") if p.is_file()}


def test_dry_run_changes_nothing(node):
    old_tree(node["tmp"] / "pgdata123")
    before = [files(node[k]) for k in ("go", "bazel", "tmp")]
    result = run(node)
    assert result.returncode == 0, result.stderr
    assert [files(node[k]) for k in ("go", "bazel", "tmp")] == before
    out = result.stdout
    assert "node-disk-gc: dry-run" in out
    assert "Go build cache" in out and "1 files" in out
    assert "Test directories" in out and "1," in out
    assert "Dry run. Run with --apply" in out
    assert "root filesystem before:" in out


def test_apply_removes_only_old_cache_entries(node):
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert files(node["go"]) == {"README", "trim.txt", "ab/new-a"}
    assert files(node["bazel"]) == {"cas/cd/new", "gc/lock", "other/old"}
    assert "root filesystem after:" in result.stdout
    assert "Removed:" in result.stdout


def test_apply_removes_old_test_directories(node):
    tmp = node["tmp"]
    old_tree(tmp / "pgdata-a")
    old_tree(tmp / "tmpabc")
    old_tree(tmp / "other-dir")  # not a test directory name
    old_tree(tmp / "pgdata-new", hours=2)  # newer than 12 h
    fresh = old_tree(tmp / "pgdata-fresh-file")
    write(fresh / "base" / "new-file")  # an old directory with a new file
    (tmp / "target").mkdir()
    write(tmp / "target" / "keep", old=48 * 3600)
    (tmp / "tmplink").symlink_to(tmp / "target")
    age(tmp / "tmplink", 48 * 3600)
    result = run(node, "--apply", "--tmp-hours", "12")
    assert result.returncode == 0, result.stderr
    assert sorted(p.name for p in tmp.iterdir()) == [
        "other-dir",
        "pgdata-fresh-file",
        "pgdata-new",
        "target",
        "tmplink",
    ]
    assert (tmp / "target" / "keep").exists()


def test_directories_in_use_stay(node):
    tmp = node["tmp"]
    cwd_dir = old_tree(tmp / "pgdata-cwd")
    arg_dir = old_tree(tmp / "pgdata-arg")
    open_dir = old_tree(tmp / "pgdata-open")
    gone = old_tree(tmp / "pgdata-gone")
    sleeper = "import time; time.sleep(60)"
    holders = [
        subprocess.Popen([sys.executable, "-c", sleeper], cwd=cwd_dir),
        subprocess.Popen([sys.executable, "-c", sleeper, str(arg_dir)]),
    ]
    try:
        with open(open_dir / "base" / "1" / "relfile", "rb"):
            time.sleep(0.3)
            result = run(node, "--apply")
    finally:
        for holder in holders:
            holder.kill()
            holder.wait()
    assert result.returncode == 0, result.stderr
    assert sorted(p.name for p in tmp.iterdir()) == [
        "pgdata-arg",
        "pgdata-cwd",
        "pgdata-open",
    ]
    assert not gone.exists()
    assert "keep (in use)" in result.stdout


def test_a_directory_that_is_not_a_cache_is_refused(node, base):
    # No Go README marker: skipped. A path that is not named disk_cache: skipped.
    elsewhere = base / "home" / "documents"
    write(elsewhere / "old", old=90 * DAY)
    (node["go"] / "README").write_text("not a Go cache\n")
    env = dict(node["env"], GOCACHE=str(node["go"]), BAZEL_DISK_CACHE=str(elsewhere))
    before = files(node["go"]), files(elsewhere)
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert (files(node["go"]), files(elsewhere)) == before
    assert "skipped (not a Go build cache" in result.stdout
    assert "skipped (not a disk_cache directory" in result.stdout


def test_age_options(node):
    result = run(node, "--apply", "--go-days", "0", "--bazel-days", "30")
    assert result.returncode == 0, result.stderr
    assert files(node["go"]) == {"README", "trim.txt"}
    assert "cas/cd/old" in files(node["bazel"])


@pytest.mark.parametrize(
    "args",
    [
        ["--delete"],
        ["--go-days"],
        ["--go-days", "x"],
        ["--tmp-hours", "-1"],
        ["--tmp-hours", "0"],
        ["--tmp-hours", "08"],
        ["--tmp-hours", "1000000"],
        ["--go-days", "99999999999999999999"],
        ["--bazel-days", "1000000"],
        ["--bazel-repo-days"],
        ["--bazel-repo-days", "x"],
        ["--bazel-repo-days", "1000000"],
        ["--bazel-repo-max-gib", "-1"],
        ["--bazel-repo-max-gib", "08"],
        ["--bazel-repo-max-gib", "1000000"],
        ["--bazel-output-days"],
        ["--bazel-output-days", "x"],
        ["--bazel-output-days", "1000000"],
        ["--bazel-output-max-gib"],
        ["--bazel-output-max-gib", "-1"],
        ["--bazel-output-max-gib", "08"],
        ["--scratch-days", "0"],
        ["--go-max-gib", "x"],
        ["extra"],
    ],
)
def test_bad_arguments_exit_2(node, args):
    result = run(node, *args)
    assert result.returncode == 2
    assert "usage:" in result.stderr
    assert "Go build cache" not in result.stdout


SLEEPER = "import time; time.sleep(60)"


def stop(*processes):
    for process in processes:
        process.kill()
        process.wait()


def remaining(tmp):
    return sorted(p.name for p in tmp.iterdir())


def namespaces_work():
    probe = subprocess.run(
        ["unshare", "-Urm", "true"], capture_output=True, check=False
    )
    return probe.returncode == 0


needs_unshare = pytest.mark.skipif(
    shutil.which("unshare") is None or not namespaces_work(),
    reason="no user and mount namespaces on this host",
)


def run_with_mounts(node, mounts, *args, env=None):
    """Run the script as a normal user in a mount namespace with bind mounts.

    The outer namespace maps the caller to root, so it can mount. The script
    then runs in a nested user namespace as uid 1000, so it is not root.
    """
    command = (
        'while [ "$1" != -- ]; do mount --bind "$1" "$2" || exit 99; shift 2; done;'
        ' shift; exec unshare -U --map-user=1000 --map-group=1000 bash "$@"'
    )
    flat = [str(p) for pair in mounts for p in pair]
    return subprocess.run(
        [
            "unshare",
            "-Urm",
            "bash",
            "-c",
            command,
            "_",
            *flat,
            "--",
            str(SCRIPT),
            *args,
        ],
        env=env or node["env"],
        capture_output=True,
        text=True,
        check=False,
    )


def mount_fixture(tmp):
    """Directories with a bind mount in them, and one that is a mount point."""
    mounted = old_tree(tmp / "pgdata-mounted")
    (mounted / "mnt").mkdir()
    spaced = old_tree(tmp / "pgdata-space")
    (spaced / "a b").mkdir()
    exact = old_tree(tmp / "tmp-exact")
    gone = old_tree(tmp / "pgdata-gone")
    sources = []
    for name in ("one", "two", "three"):
        source = tmp.parent / f"source-{name}"
        write(source / "precious", old=48 * 3600)
        sources.append(source)
    mounts = [
        (sources[0], mounted / "mnt"),
        (sources[1], spaced / "a b"),
        (sources[2], exact),
    ]
    for path in (mounted / "mnt", spaced / "a b", mounted, spaced, exact, *sources):
        age(path, 48 * 3600)
    return sources, mounts, gone


@needs_unshare
def test_a_mount_point_under_a_directory_keeps_it(node):
    tmp = node["tmp"]
    sources, mounts, gone = mount_fixture(tmp)
    result = run_with_mounts(node, mounts, "--apply")
    assert result.returncode == 0, result.stdout + result.stderr
    assert remaining(tmp) == ["pgdata-mounted", "pgdata-space", "tmp-exact"]
    assert result.stdout.count("keep (mount)") == 3
    assert all((source / "precious").exists() for source in sources)
    assert not gone.exists()


@needs_unshare
def test_a_symlinked_tmp_directory_does_not_hide_a_mount(node, base):
    tmp = node["tmp"]
    sources, mounts, gone = mount_fixture(tmp)
    link = base / "link-to-tmp"
    link.symlink_to(tmp)
    env = dict(node["env"], GC_TMP_DIR=str(link))
    result = run_with_mounts(node, mounts, "--apply", env=env)
    assert result.returncode == 0, result.stdout + result.stderr
    assert remaining(tmp) == ["pgdata-mounted", "pgdata-space", "tmp-exact"]
    assert result.stdout.count("keep (mount)") == 3
    assert f"in {tmp}" in result.stdout  # the real path
    assert all((source / "precious").exists() for source in sources)
    assert not gone.exists()


def test_a_unix_socket_path_keeps_the_directory(node):
    # A short directory keeps the socket path under the AF_UNIX limit.
    tmp = Path(tempfile.mkdtemp(prefix="g", dir="/tmp"))
    env = dict(node["env"], GC_TMP_DIR=str(tmp))
    held = old_tree(tmp / "pgdata-sock")
    gone = old_tree(tmp / "pgdata-gone")
    code = (
        "import socket, sys, time\n"
        "s = socket.socket(socket.AF_UNIX)\n"
        "s.bind(sys.stdin.readline().strip())\n"
        "print('bound', flush=True)\n"
        "time.sleep(60)\n"
    )
    holder = subprocess.Popen(
        [sys.executable, "-c", code],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        text=True,
    )
    try:
        holder.stdin.write(f"{held}/.s\n")
        holder.stdin.flush()
        assert holder.stdout.readline().strip() == "bound"
        # The new socket file and directory time would keep the directory.
        age(held / ".s", 48 * 3600)
        age(held, 48 * 3600)
        result = run(node, "--apply", env=env)
        survivors = remaining(tmp)
    finally:
        stop(holder)
        subprocess.run(["chmod", "-R", "u+w", str(tmp)], check=False)
        shutil.rmtree(tmp, ignore_errors=True)
    assert result.returncode == 0, result.stderr
    assert survivors == ["pgdata-sock"]
    assert not gone.exists()


def test_a_binary_run_from_the_directory_keeps_it(node):
    tmp = node["tmp"]
    held = old_tree(tmp / "pgdata-exe")
    binary = held / "sleep"
    shutil.copy2(shutil.which("sleep"), binary)
    age(binary, 48 * 3600)
    age(held, 48 * 3600)
    gone = old_tree(tmp / "pgdata-gone")
    # argv[0] is "sleep", so only the executable and its mappings name the path.
    holder = subprocess.Popen(["sleep", "60"], executable=str(binary))
    try:
        time.sleep(0.3)
        result = run(node, "--apply")
    finally:
        stop(holder)
    assert result.returncode == 0, result.stderr
    assert remaining(tmp) == ["pgdata-exe"]
    assert not gone.exists()


def test_a_mapped_library_keeps_the_directory(node):
    tmp = node["tmp"]
    held = old_tree(tmp / "pgdata-maps")
    library = held / "libm-copy.so"
    libm = next(Path("/lib").rglob("libm.so.6"), None)
    if libm is None:
        pytest.skip("no libm.so.6 on this host")
    shutil.copy2(libm.resolve(), library)
    age(library, 48 * 3600)
    age(held, 48 * 3600)
    gone = old_tree(tmp / "pgdata-gone")
    # The path comes through stdin, so no argument, variable or open file has it.
    code = (
        "import ctypes, sys, time\n"
        "ctypes.CDLL(sys.stdin.readline().strip())\n"
        "print('loaded', flush=True)\n"
        "time.sleep(60)\n"
    )
    holder = subprocess.Popen(
        [sys.executable, "-c", code],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        text=True,
    )
    try:
        holder.stdin.write(f"{library}\n")
        holder.stdin.flush()
        assert holder.stdout.readline().strip() == "loaded"
        result = run(node, "--apply")
    finally:
        stop(holder)
    assert result.returncode == 0, result.stderr
    assert remaining(tmp) == ["pgdata-maps"]
    assert not gone.exists()


def test_an_environment_value_keeps_the_directory(node):
    tmp = node["tmp"]
    held = old_tree(tmp / "pgdata-env")
    gone = old_tree(tmp / "pgdata-gone")
    env = {"PATH": os.environ["PATH"], "TMPDIR": str(held)}
    holder = subprocess.Popen([sys.executable, "-c", SLEEPER], env=env)
    try:
        time.sleep(0.3)
        result = run(node, "--apply")
    finally:
        stop(holder)
    assert result.returncode == 0, result.stderr
    assert remaining(tmp) == ["pgdata-env"]
    assert not gone.exists()


def locked_tree(path):
    """An old directory with an unreadable subdirectory that holds a file."""
    old_tree(path)
    inner = path / "private"
    write(inner / "file", old=48 * 3600)
    age(inner, 48 * 3600)
    age(path, 48 * 3600)
    inner.chmod(0)
    return path, inner


def unlock(path):
    subprocess.run(["chmod", "-R", "u+rwX", str(path)], check=False)


def test_an_unreadable_subdirectory_is_kept_in_a_dry_run(node):
    locked, _ = locked_tree(node["tmp"] / "pgdata-locked")
    try:
        result = run(node)
    finally:
        unlock(locked)
    assert result.returncode == 0, result.stderr
    assert locked.exists()
    assert "keep (unreadable; --apply opens it first)" in result.stdout


def test_an_unreadable_subdirectory_does_not_stop_the_run(node):
    tmp = node["tmp"]
    locked, _ = locked_tree(tmp / "pgdata-locked")
    other = old_tree(tmp / "pgdata-other")
    try:
        result = run(node, "--apply")
    finally:
        if locked.exists():
            unlock(locked)
    assert result.returncode == 0, result.stderr
    assert not other.exists()
    assert not locked.exists()
    assert "failed:" not in result.stdout


def test_an_unreadable_subdirectory_does_not_hide_a_newer_file(node):
    tmp = node["tmp"]
    locked, inner = locked_tree(tmp / "pgdata-locked")
    inner.chmod(0o700)
    deep = inner / "deep"
    write(deep / "fresh")  # a file from the last hour, two levels down
    deep.chmod(0)
    age(inner, 48 * 3600)
    age(locked, 48 * 3600)
    inner.chmod(0)
    try:
        result = run(node, "--apply")
        inner_mode = inner.stat().st_mode & 0o777
        inner.chmod(0o100)  # search only, so that deep can be examined
        modes = (inner_mode, deep.stat().st_mode & 0o777)
    finally:
        unlock(locked)
    assert result.returncode == 0, result.stderr
    assert locked.exists()
    assert (deep / "fresh").exists()
    assert "keep (newer file)" in result.stdout
    # The directory stays, so the modes that the check changed are put back.
    assert modes == (0, 0)


def test_a_failed_removal_is_reported_and_the_run_goes_on(node, base):
    tmp = node["tmp"]
    stuck = old_tree(tmp / "pgdata-stuck")
    other = old_tree(tmp / "pgdata-other")
    fake = base / "bin"
    fake.mkdir()
    (fake / "rm").write_text(
        '#!/bin/sh\ncase "$*" in *pgdata-stuck*) exit 1 ;; esac\nexec /bin/rm "$@"\n'
    )
    (fake / "rm").chmod(0o755)
    env = dict(node["env"], PATH=f"{fake}:{os.environ['PATH']}")
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert f"failed: {stuck}" in result.stdout
    assert stuck.exists() and not other.exists()
    # Only the removed directory counts: 100 B in one file, not 200 B.
    assert "Removed:" in result.stdout


def test_a_newline_in_a_name_keeps_the_directory(node):
    tmp = node["tmp"]
    odd = old_tree(tmp / "pgdata-a\nb")
    other = old_tree(tmp / "pgdata-other")
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert odd.exists() and not other.exists()
    assert "keep (name has a newline)" in result.stdout


def test_symlinks_in_a_cache_are_not_followed(node, base):
    outside = base / "outside"
    keep = write(outside / "precious", old=90 * DAY)
    (node["go"] / "ab" / "filelink").symlink_to(keep)
    (node["go"] / "ab" / "dirlink").symlink_to(outside, target_is_directory=True)
    (node["bazel"] / "cas" / "cd" / "dirlink").symlink_to(
        outside, target_is_directory=True
    )
    for link in (
        node["go"] / "ab" / "filelink",
        node["go"] / "ab" / "dirlink",
        node["bazel"] / "cas" / "cd" / "dirlink",
    ):
        age(link, 90 * DAY)
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert keep.exists()
    assert (node["go"] / "ab" / "dirlink").is_symlink()
    assert (node["go"] / "ab" / "filelink").is_symlink()


def test_the_go_fuzz_corpus_stays(node):
    write(node["go"] / "fuzz" / "pkg" / "Fuzz" / "seed", old=30 * DAY)
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert "fuzz/pkg/Fuzz/seed" in files(node["go"])


def test_ages_are_exact(node):
    write(node["go"] / "ab" / "two-and-a-half", old=int(2.5 * DAY))
    write(node["go"] / "ab" / "one-and-a-half", old=int(1.5 * DAY))
    result = run(node, "--apply", "--go-days", "2")
    assert result.returncode == 0, result.stderr
    names = files(node["go"])
    assert "ab/two-and-a-half" not in names
    assert "ab/one-and-a-half" in names


@pytest.mark.parametrize(
    "value", ["/", "relative", "{tmp}/", "{home}", "{parent}", "{link_home}"]
)
def test_unsafe_tmp_directories_are_refused(node, base, value):
    link = base / "link-home"
    link.symlink_to(node["home"])
    path = value.format(
        tmp=node["tmp"],
        home=node["home"],
        parent=node["home"].parent,
        link_home=link,
    )
    env = dict(node["env"], GC_TMP_DIR=path)
    result = run(node, "--apply", env=env)
    assert result.returncode == 2
    assert "GC_TMP_DIR" in result.stderr
    assert (node["home"] / ".cache" / "go-build" / "ab" / "old-a").exists()


@pytest.mark.parametrize("suffix", ["", "/", "//"])
def test_a_cache_path_with_trailing_slashes_works(node, suffix):
    env = dict(node["env"], GOCACHE=str(node["go"]) + suffix)
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert "ab/old-a" not in files(node["go"])
    assert "ab/new-a" in files(node["go"])


@pytest.mark.parametrize("where", ["home", "parent"])
def test_a_go_cache_that_holds_the_home_directory_is_refused(node, where):
    # A Go README in the home directory must not make it a cache.
    holder = {"home": node["home"], "parent": node["home"].parent}[where]
    (holder / "README").write_text(GO_README)
    victim = write(node["home"] / "documents" / "old-file", old=90 * DAY)
    for suffix in ("", "/"):
        env = dict(node["env"], GOCACHE=str(holder) + suffix)
        result = run(node, "--apply", env=env)
        assert result.returncode == 0, result.stderr
        assert victim.exists()
        assert "skipped (not a Go build cache, or it holds the home" in result.stdout


needs_root_probe = pytest.mark.skipif(
    shutil.which("unshare") is None or not namespaces_work(),
    reason="no user namespace on this host: root cannot be tested",
)


def run_as_root_namespace(node, base, env, clean_env=False):
    """Run the script as uid 0 in a user namespace, optionally with env -i."""
    command = ["unshare", "-Ur"]
    if clean_env:
        command += ["env", "-i", *[f"{k}={v}" for k, v in env.items()]]
    command += ["bash", str(SCRIPT), "--apply"]
    return subprocess.run(
        command,
        env=None if clean_env else env,
        capture_output=True,
        text=True,
        check=False,
    )


@needs_root_probe
@pytest.mark.parametrize("clean_env", [False, True])
@pytest.mark.parametrize(
    "disguise", ["shim", "function", "euid", "euid and uid", "all of them"]
)
def test_root_is_refused_with_no_exception(node, base, clean_env, disguise):
    # Nothing the caller controls may hide root: a program named id, an
    # exported function named id, or EUID and UID in the environment (bash
    # imports them).
    fake = base / "bin"
    fake.mkdir()
    (fake / "id").write_text("#!/bin/sh\necho 1000\n")
    (fake / "id").chmod(0o755)
    old_tree(node["tmp"] / "pgdata-a")
    before = files(node["tmp"]), files(node["go"]), files(node["bazel"])
    env = dict(node["env"])
    if disguise in ("shim", "all of them"):
        env["PATH"] = f"{fake}:{env['PATH']}"
    if disguise in ("function", "all of them"):
        env["BASH_FUNC_id%%"] = "() { echo 1000; }"
    if disguise in ("euid", "euid and uid", "all of them"):
        env["EUID"] = "1000"
    if disguise in ("euid and uid", "all of them"):
        env["UID"] = "1000"
    result = run_as_root_namespace(node, base, env, clean_env)
    assert result.returncode == 2, result.stdout + result.stderr
    assert "not as root" in result.stderr
    assert (files(node["tmp"]), files(node["go"]), files(node["bazel"])) == before


@pytest.mark.parametrize("home", ["", "relative"])
def test_home_must_be_an_absolute_path(node, home):
    env = dict(node["env"], HOME=home)
    del env["GOCACHE"]
    result = run(node, "--apply", env=env)
    assert result.returncode == 2
    assert "HOME" in result.stderr


def test_a_double_slash_path_is_collapsed(node):
    old_tree(node["tmp"] / "pgdata-a")
    env = dict(node["env"], GC_TMP_DIR="/" + str(node["tmp"]))
    result = run(node, env=env)
    assert result.returncode == 0, result.stderr
    assert f"Test directories in {node['tmp']} " in result.stdout
    assert "//" not in result.stdout.split("Test directories in")[1].split(" ")[0]


def test_a_proc_root_path_does_not_pass_the_home_guards(node):
    # /proc/self/root/<home> is the home directory by another name.
    alias = "/proc/self/root" + str(node["home"])
    env = dict(node["env"], GC_TMP_DIR=alias)
    result = run(node, "--apply", env=env)
    assert result.returncode == 2
    assert "GC_TMP_DIR" in result.stderr
    (node["home"] / "README").write_text(GO_README)
    victim = write(node["home"] / "documents" / "old-file", old=90 * DAY)
    env = dict(node["env"], GOCACHE=alias)
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert victim.exists()
    assert "skipped (not a Go build cache" in result.stdout


@needs_unshare
def test_the_source_of_a_bind_mount_keeps_the_directory(node, base):
    tmp = node["tmp"]
    source = old_tree(tmp / "pgdata-source")
    inside = old_tree(tmp / "pgdata-inside")
    gone = old_tree(tmp / "pgdata-gone")
    elsewhere = [base / "elsewhere-one", base / "elsewhere-two"]
    for path in elsewhere:
        path.mkdir()
    # One bind mount of the directory, one of a directory inside another one.
    mounts = [(source, elsewhere[0]), (inside / "base", elsewhere[1])]
    result = run_with_mounts(node, mounts, "--apply")
    assert result.returncode == 0, result.stdout + result.stderr
    assert remaining(tmp) == ["pgdata-inside", "pgdata-source"]
    assert result.stdout.count("keep (mount source)") == 2
    assert (source / "base" / "1" / "relfile").exists()
    assert (inside / "base" / "1" / "relfile").exists()
    assert not gone.exists()


def test_a_bazel_cache_symlink_to_the_home_directory_is_refused(node, base):
    # A link named disk_cache that points at $HOME must not make it a cache.
    home = node["home"]
    victim = write(home / "ac" / "f", old=90 * DAY)
    link = base / "disk_cache"
    link.symlink_to(home, target_is_directory=True)
    for path in (link, str(link) + "/"):
        env = dict(node["env"], BAZEL_DISK_CACHE=str(path))
        result = run(node, "--apply", env=env)
        assert result.returncode == 0, result.stderr
        assert victim.exists()
        assert "Bazel disk cache" in result.stdout
        assert (
            "skipped (not a disk_cache directory, or it holds the home" in result.stdout
        )


def test_a_bazel_cache_symlink_to_a_real_cache_works(node, base):
    link = base / "disk_cache"
    link.symlink_to(node["bazel"], target_is_directory=True)
    env = dict(node["env"], BAZEL_DISK_CACHE=str(link))
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert files(node["bazel"]) == {"cas/cd/new", "gc/lock", "other/old"}


def test_a_bazel_cache_that_holds_the_home_directory_is_refused(node, base):
    # A directory named disk_cache that holds the home directory.
    holder = base / "holder" / "disk_cache"
    home = holder / "home"
    home.mkdir(parents=True)
    victim = write(holder / "ac" / "f", old=90 * DAY)
    env = dict(node["env"], HOME=str(home), BAZEL_DISK_CACHE=str(holder))
    del env["GOCACHE"]
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert victim.exists()
    assert "skipped (not a disk_cache directory, or it holds the home" in result.stdout


def test_a_bazel_cache_link_to_a_directory_not_named_disk_cache(node, base):
    # The link is named disk_cache, but the real directory is named x.
    real = base / "x"
    victim = write(real / "ac" / "q" / "f", old=90 * DAY)
    link = base / "disk_cache"
    link.symlink_to(real, target_is_directory=True)
    env = dict(node["env"], BAZEL_DISK_CACHE=str(link))
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert victim.exists()
    assert "skipped (not a disk_cache directory" in result.stdout


GIB = 1024**3


def test_the_go_cache_is_capped_oldest_first(node):
    # Sparse files: their size counts, but they take no disk.
    go = node["go"]
    for name, days in (("c1", 2.5), ("c2", 2.0), ("c3", 1.0)):
        path = go / "cd" / name
        path.parent.mkdir(parents=True, exist_ok=True)
        with open(path, "wb") as f:
            f.truncate(GIB)
        age(path, int(days * DAY))
    result = run(node, "--apply", "--go-max-gib", "3")
    assert result.returncode == 0, result.stderr
    # 3 GiB plus ab/new-a is over the cap: the oldest entry goes.
    assert files(go) == {"README", "trim.txt", "ab/new-a", "cd/c2", "cd/c3"}
    assert "over 3 GiB" in result.stdout


def test_the_go_cache_under_the_cap_keeps_new_files(node):
    result = run(node, "--apply", "--go-max-gib", "1")
    assert result.returncode == 0, result.stderr
    assert files(node["go"]) == {"README", "trim.txt", "ab/new-a"}


def sparse(path, size):
    """A file whose size counts, but that takes no disk."""
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "wb") as f:
        f.truncate(size)
    return path


def download(cache, digit, days, size=100):
    """One entry of the download cache, last used some days ago."""
    entry = cache / "content_addressable" / "sha256" / (digit * 64)
    age(sparse(entry / "file", size), days * DAY)
    return entry


def extracted(cache, digit, days, size=100):
    """One extracted repository. Its files have the old times of an archive."""
    entry = (
        cache / "contents" / (digit * 64) / f"{digit * 8}-0000-4000-8000-000000000000"
    )
    age(sparse(entry / "pkg" / "source", size), 4000 * DAY)
    age(entry / "pkg", 4000 * DAY)
    age(entry, 4000 * DAY)
    write(marker(entry), old=days * DAY)
    return entry


def marker(entry):
    return entry.with_name(entry.name + ".recorded_inputs")


@pytest.fixture
def repo_cache(node):
    # The default path under HOME, so BAZEL_REPO_CACHE is not set.
    path = node["home"] / ".cache" / "bazel" / "repository_cache"
    path.mkdir(parents=True)
    return path


def test_a_dry_run_keeps_the_repository_cache(node, repo_cache):
    download(repo_cache, "a", 20)
    extracted(repo_cache, "b", 20)
    before = sorted(repo_cache.rglob("*"))
    result = run(node)
    assert result.returncode == 0, result.stderr
    # No lock file and no trash directory either.
    assert sorted(repo_cache.rglob("*")) == before
    assert (
        f"Bazel repository cache {repo_cache} (older than 7 days, or over 8 GiB):"
        " 2 entries, 200.0 B" in result.stdout
    )


def test_apply_removes_unused_repository_cache_entries_whole(node, repo_cache):
    old = [download(repo_cache, "a", 7.5), extracted(repo_cache, "b", 7.5)]
    new = [download(repo_cache, "c", 6.5), extracted(repo_cache, "d", 6.5)]
    # A read-only directory in a repository does not stop the removal.
    (old[1] / "pkg").chmod(0o555)
    old[1].chmod(0o555)
    # Files that are not entries stay.
    others = [
        write(repo_cache / "loose", old=90 * DAY),
        write(repo_cache / "other" / ("a" * 64) / "x" / "f", old=90 * DAY),
        write(repo_cache / "contents" / "not-a-hash" / "x" / "f", old=90 * DAY),
        write(repo_cache / "content_addressable" / "sha256" / "x" / "f", old=90 * DAY),
    ]
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert not any(entry.exists() for entry in old)
    assert not marker(old[1]).exists()
    # The old files in an entry that is in use stay: output bases link to it.
    assert (new[0] / "file").exists()
    assert (new[1] / "pkg" / "source").exists() and marker(new[1]).exists()
    assert all(other.exists() for other in others)
    assert list((repo_cache / "contents" / "_trash").iterdir()) == []
    assert "2 entries, 200.0 B" in result.stdout
    assert "failed" not in result.stdout


def test_the_repository_cache_age_option(node, repo_cache):
    old, new = download(repo_cache, "a", 3), extracted(repo_cache, "b", 1)
    result = run(node, "--apply", "--bazel-repo-days", "2")
    assert result.returncode == 0, result.stderr
    assert not old.exists() and new.exists()


def test_the_repository_cache_is_capped_least_recently_used_first(node, repo_cache):
    # Both kinds of entry share one cap and one order.
    entries = [
        extracted(repo_cache, "a", 5, GIB),
        download(repo_cache, "b", 4, GIB),
        extracted(repo_cache, "c", 3, GIB),
        download(repo_cache, "d", 2, GIB),
    ]
    result = run(node, "--apply", "--bazel-repo-max-gib", "2")
    assert result.returncode == 0, result.stderr
    assert [entry.exists() for entry in entries] == [False, False, True, True]
    assert "2 entries, 2.0 GiB" in result.stdout
    result = run(node, "--apply", "--bazel-repo-max-gib", "2")
    assert [entry.exists() for entry in entries] == [False, False, True, True]
    assert "over 2 GiB): 0 entries, 0.0 B" in result.stdout


def test_the_default_repository_cache_cap_is_8_gib(node, repo_cache):
    entries = [
        download(repo_cache, d, 2 - i / 10, 4 * GIB) for i, d in enumerate("abc")
    ]
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert [entry.exists() for entry in entries] == [False, True, True]


def test_a_hard_link_in_the_repository_cache_counts_once(node, repo_cache):
    # Bazel links a download into the repository that asked for it.
    blob = download(repo_cache, "a", 3, GIB)
    repo = extracted(repo_cache, "b", 2)
    os.link(blob / "file", repo / "blob")
    kept = run(node, "--apply", "--bazel-repo-max-gib", "2")
    assert blob.exists() and repo.exists(), kept.stdout
    # The download alone frees nothing, so the repository goes too.
    result = run(node, "--apply", "--bazel-repo-max-gib", "0")
    assert result.returncode == 0, result.stderr
    assert not blob.exists() and not repo.exists()
    assert "2 entries, 1.0 GiB" in result.stdout


@pytest.mark.parametrize("mode", [fcntl.LOCK_SH, fcntl.LOCK_EX])
def test_a_running_bazel_command_keeps_the_repository_cache(node, repo_cache, mode):
    old = [download(repo_cache, "a", 20), extracted(repo_cache, "b", 20)]
    # The same kind of lock as in Bazel: a POSIX record lock.
    with open(repo_cache / "contents" / "gc_lock", "w+") as lock:
        fcntl.lockf(lock, mode)
        result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert all(entry.exists() for entry in old) and marker(old[1]).exists()
    assert "keep all (a Bazel command is running)" in result.stdout
    result = run(node, "--apply")
    assert not any(entry.exists() for entry in old), result.stdout


def test_a_repository_in_use_stays(node, repo_cache):
    held, gone = extracted(repo_cache, "a", 20), extracted(repo_cache, "b", 20)
    with open(held / "pkg" / "source", "rb"):
        result = run(node, "--apply", "--bazel-repo-max-gib", "0")
    assert result.returncode == 0, result.stderr
    assert held.exists() and marker(held).exists() and not gone.exists()
    assert f"keep (in use): {held}" in result.stdout


def test_leftovers_in_the_repository_cache_go(node, repo_cache):
    # The trash of a run that stopped, and an entry that Bazel did not finish.
    trash = write(repo_cache / "contents" / "_trash" / "left" / "f")
    unfinished = extracted(repo_cache, "a", 0)
    marker(unfinished).unlink()
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert not trash.parent.exists()
    assert unfinished.exists()  # New: its age is the time that it arrived.
    result = run(node, "--apply", "--bazel-repo-days", "0")
    assert not unfinished.exists(), result.stdout


def test_symlinks_in_the_repository_cache_are_not_followed(node, repo_cache, base):
    outside = base / "outside"
    keep = write(outside / "precious", old=90 * DAY)
    entry = extracted(repo_cache, "a", 20)
    (entry / "link").symlink_to(outside, target_is_directory=True)
    parent = entry.parent
    (parent / "linked").symlink_to(outside, target_is_directory=True)
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert not entry.exists()
    assert keep.exists() and (parent / "linked").is_symlink()


@pytest.mark.parametrize("name", ["contents", "content_addressable", "contents/_trash"])
def test_a_symlink_out_of_the_repository_cache_is_refused(node, repo_cache, base, name):
    outside = base / "outside"
    victims = [download(outside, "a", 90) / "file"]
    victims.append(extracted(outside, "b", 90) / "pkg" / "source")
    link = repo_cache / name
    link.parent.mkdir(exist_ok=True)
    link.symlink_to(outside / name.split("/")[0], target_is_directory=True)
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert all(victim.exists() for victim in victims)
    assert f"keep all (a symlink): {link}" in result.stdout


@pytest.mark.parametrize("case", ["name", "home", "holds home", "link", "missing"])
def test_unsafe_repository_cache_paths_are_refused(node, base, case):
    env = dict(node["env"])
    link = base / "links" / "repository_cache"
    link.parent.mkdir()
    if case == "name":
        cache = path = base / "documents"
    elif case == "home":
        cache = node["home"]
        link.symlink_to(cache, target_is_directory=True)
        path = link
    elif case == "holds home":
        cache = path = base / "holder" / "repository_cache"
        (cache / "home").mkdir(parents=True)
        env["HOME"] = str(cache / "home")
    elif case == "link":
        # The link has the right name, but the real directory does not.
        cache = base / "documents"
        cache.mkdir()
        link.symlink_to(cache, target_is_directory=True)
        path = link
    else:
        cache, path = base / "documents", base / "missing" / "repository_cache"
    entries = [download(cache, "a", 90), extracted(cache, "b", 90)]
    for suffix in ("", "/"):
        env["BAZEL_REPO_CACHE"] = str(path) + suffix
        result = run(node, "--apply", "--bazel-repo-max-gib", "0", env=env)
        assert result.returncode == 0, result.stderr
        assert all(entry.exists() for entry in entries)
        assert "skipped (not a repository_cache directory" in result.stdout


def test_a_repository_cache_of_another_user_is_refused(node, repo_cache, base):
    # A stat program that names another owner stands in for chown.
    entry = download(repo_cache, "a", 90)
    fake = base / "bin"
    fake.mkdir()
    real = shutil.which("stat")
    (fake / "stat").write_text(
        '#!/bin/sh\ncase "$*" in *%u*repository_cache) echo 4242; exit ;; esac\n'
        f'exec {real} "$@"\n'
    )
    (fake / "stat").chmod(0o755)
    env = dict(node["env"], PATH=f"{fake}:{os.environ['PATH']}")
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert entry.exists()
    assert "not owned by the caller" in result.stdout


def test_a_symlink_to_a_real_repository_cache_works(node, repo_cache, base):
    old = download(repo_cache, "a", 20)
    link = base / "any-name"
    link.symlink_to(repo_cache, target_is_directory=True)
    env = dict(node["env"], BAZEL_REPO_CACHE=str(link))
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert not old.exists()


BAZEL_README = (
    "WORKSPACE: /home/op/repo\n\nThis directory was generated by Bazel.\n"
    "Do not attempt to modify or delete any files in this directory.\n"
)


def output_base(root, digit, days, size=100):
    """A Bazel output base whose last command ran some days ago."""
    path = root / (digit * 32)
    write(path / "README").write_text(BAZEL_README)
    write(path / "lock", 10)
    write(path / "server" / "jvm.out", 10)
    source = sparse(path / "external" / "repo" / "source", size)
    # Files that Bazel does not write at each command have any time.
    age(source, 4000 * DAY)
    age(path / "README", 4000 * DAY)
    for used in (path / "lock", path / "server" / "jvm.out", path / "server"):
        age(used, days * DAY)
    return path


@pytest.fixture
def output_root(node):
    path = node["home"] / ".cache" / "bazel" / "_bazel_op"
    path.mkdir(parents=True)
    node["env"]["BAZEL_OUTPUT_USER_ROOT"] = str(path)
    return path


def summary(result):
    """The line, for example "1, 20.1 KiB", without the directory sizes."""
    (line,) = [x for x in result.stdout.splitlines() if "GiB): " in x and "bases" in x]
    return line


def test_a_dry_run_keeps_the_output_bases(node, output_root):
    output_base(output_root, "a", 3, GIB)
    output_base(output_root, "b", 1)
    before = {p: p.lstat().st_mtime_ns for p in output_root.rglob("*")}
    result = run(node)
    assert result.returncode == 0, result.stderr
    assert {p: p.lstat().st_mtime_ns for p in output_root.rglob("*")} == before
    line = (
        f"Bazel output bases {output_root} (idle for 2 days, or over 8 GiB): 1, 1.0 GiB"
    )
    assert line in result.stdout
    assert "Reclaimable: 1.0 GiB" in result.stdout


def test_apply_removes_idle_output_bases(node, output_root):
    old, new = (
        output_base(output_root, "a", 2.5, GIB),
        output_base(output_root, "b", 1.5),
    )
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert not old.exists() and (new / "external" / "repo" / "source").exists()
    assert "Reclaimable: 1.0 GiB" in result.stdout
    assert "Removed: 1.0 GiB" in result.stdout


def test_the_default_output_root_is_that_of_the_user(node):
    names = [
        subprocess.run(["id", flag], capture_output=True, text=True).stdout.strip()
        for flag in ("-un", "-u")
    ]
    name = names[0] or names[1]
    old = output_base(node["home"] / ".cache" / "bazel" / f"_bazel_{name}", "a", 3)
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert not old.exists(), result.stdout


def test_the_output_base_age_option(node, output_root):
    old, new = output_base(output_root, "a", 6), output_base(output_root, "b", 4)
    result = run(node, "--apply", "--bazel-output-days", "5")
    assert result.returncode == 0, result.stderr
    assert not old.exists() and new.exists()


@pytest.mark.parametrize(
    "name",
    [
        "command.log",
        "lock",
        "javalog.properties",
        "MODULE.bazel.lock",
        "server",
        "server/cmdline",
    ],
)
def test_the_newest_bazel_file_sets_the_last_use(node, output_root, name):
    used = output_base(output_root, "a", 9)
    if name != "server":
        write(used / name)
    age(used / "server", 9 * DAY)
    age(used / name, 1 * DAY)
    age(used, 9 * DAY)
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert used.exists(), result.stdout


@pytest.mark.parametrize("days,kept", [(1, True), (9, False)])
def test_an_output_base_without_those_files_uses_its_own_time(
    node, output_root, days, kept
):
    path = write(output_root / ("a" * 32) / "README").parent
    (path / "README").write_text(BAZEL_README)
    age(path, days * DAY)
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert path.exists() is kept


def test_idle_output_bases_are_capped_oldest_first(node, output_root):
    bases = [
        output_base(output_root, digit, days, GIB)
        for digit, days in (("c", 1.8), ("a", 1.5), ("d", 1.0), ("b", 0.5))
    ]
    # Over the cap by the size of the directories and small files.
    result = run(node, "--apply", "--bazel-output-max-gib", "3")
    assert result.returncode == 0, result.stderr
    assert [b.exists() for b in bases] == [False, False, True, True]
    assert "over 3 GiB): 2, 2.0 GiB" in summary(result)
    result = run(node, "--apply", "--bazel-output-max-gib", "3")
    assert [b.exists() for b in bases] == [False, False, True, True]
    assert "over 3 GiB): 0, 0.0 B" in summary(result)


def test_the_default_output_base_cap_is_8_gib(node, output_root):
    bases = [
        output_base(output_root, d, 1 - i / 10, 3 * GIB) for i, d in enumerate("abc")
    ]
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert [b.exists() for b in bases] == [False, True, True]


def test_an_output_base_in_use_does_not_count_for_the_cap(node, output_root):
    busy = output_base(output_root, "a", 1, 9 * GIB)
    idle = output_base(output_root, "b", 1)
    (busy / "server" / "server.pid.txt").write_text(str(os.getpid()))
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert busy.exists() and idle.exists()


def test_other_directories_in_the_output_root_stay(node, output_root):
    old = output_base(output_root, "a", 90)
    others = [output_root / "install", output_root / "cache", output_root / ("b" * 31)]
    others += [output_root / ("C" * 32), output_root / ("d" * 33)]
    for path in others:
        output_base(output_root, "e", 90).rename(path)
    installed = output_base(output_root / "install", "f", 90)
    unmarked = output_base(output_root, "0", 90)
    (unmarked / "README").write_text("my project\n")
    no_readme = output_base(output_root, "1", 90)
    (no_readme / "README").unlink()
    linked_readme = output_base(output_root, "2", 90)
    (linked_readme / "README").unlink()
    (linked_readme / "README").symlink_to(installed / "README")
    result = run(node, "--apply", "--bazel-output-max-gib", "0")
    assert result.returncode == 0, result.stderr
    assert not old.exists()
    others += [installed, unmarked, no_readme, linked_readme]
    assert [path for path in others if not (path / "lock").exists()] == []


def test_an_output_base_that_a_process_uses_stays(node, output_root):
    opened, cwd, argument, gone = (output_base(output_root, d, 9) for d in "abcd")
    holders = [
        subprocess.Popen([sys.executable, "-c", SLEEPER], cwd=cwd / "external"),
        subprocess.Popen([sys.executable, "-c", SLEEPER, f"--output_base={argument}"]),
    ]
    try:
        with open(opened / "external" / "repo" / "source", "rb"):
            time.sleep(0.3)
            result = run(node, "--apply")
    finally:
        stop(*holders)
    assert result.returncode == 0, result.stderr
    assert opened.exists() and cwd.exists() and argument.exists()
    assert not gone.exists()
    assert result.stdout.count(f"keep (in use): {output_root}/") == 3


def test_an_output_base_with_a_live_server_stays(node, output_root):
    live, dead = output_base(output_root, "a", 9), output_base(output_root, "b", 9)
    ended = subprocess.Popen(["true"])
    ended.wait()
    for path, pid in ((live, os.getpid()), (dead, ended.pid)):
        age(write(path / "server" / "server.pid.txt"), 9 * DAY)
        (path / "server" / "server.pid.txt").write_text(f"{pid}\n")
        age(path / "server" / "server.pid.txt", 9 * DAY)
        age(path / "server", 9 * DAY)
    result = run(node, "--apply", "--bazel-output-max-gib", "0")
    assert result.returncode == 0, result.stderr
    assert live.exists() and not dead.exists()
    assert f"keep (live server): {live}" in result.stdout


@pytest.fixture
def no_scan(base):
    """A PATH whose readlink finds nothing, so that only the lock can keep an
    output base: the process that holds a lock also has the file open."""
    fake = base / "no-scan"
    fake.mkdir()
    (fake / "readlink").write_text("#!/bin/sh\nexit 1\n")
    (fake / "readlink").chmod(0o755)
    return f"{fake}:{os.environ['PATH']}"


@pytest.mark.parametrize("take", [fcntl.lockf, fcntl.flock])
def test_a_locked_output_base_stays(node, output_root, no_scan, take):
    locked, gone = output_base(output_root, "a", 9), output_base(output_root, "b", 9)
    env = dict(node["env"], PATH=no_scan)
    with open(locked / "lock", "r+") as lock:
        take(lock, fcntl.LOCK_EX)
        result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert locked.exists() and not gone.exists()
    assert f"keep (locked): {locked}" in result.stdout
    result = run(node, "--apply", env=env)
    assert not locked.exists(), result.stdout


@pytest.mark.parametrize("change", ["server", "use"])
def test_an_output_base_is_checked_again_before_the_removal(
    node, output_root, base, change
):
    # A du program that stands in for a Bazel command between scan and removal.
    path = output_base(output_root, "a", 9, GIB)
    fake = base / "bin"
    fake.mkdir()
    action = {
        "server": f"echo {os.getpid()} >{path}/server/server.pid.txt",
        "use": f"touch {path}/lock",
    }[change]
    (fake / "du").write_text(f'#!/bin/sh\n{action}\nexec {shutil.which("du")} "$@"\n')
    (fake / "du").chmod(0o755)
    env = dict(node["env"], PATH=f"{fake}:{os.environ['PATH']}")
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert (path / "external" / "repo" / "source").exists()
    reason = {"server": "live server", "use": "used after the scan"}[change]
    assert f"keep ({reason}): {path}" in result.stdout
    assert "Removed: 1.0 GiB" not in result.stdout


def test_read_only_files_in_an_output_base_go(node, output_root, base):
    old = output_base(output_root, "a", 9)
    # A file in a Bazel cache that the output base links to keeps its mode.
    cached = write(base / "cached")
    os.link(cached, old / "external" / "repo" / "linked")
    for path in (cached, old / "external" / "repo" / "source"):
        path.chmod(0o444)
    (old / "external" / "repo").chmod(0o555)
    (old / "external").chmod(0)
    old.chmod(0o555)
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert not old.exists(), result.stdout
    assert cached.stat().st_mode & 0o777 == 0o444


def test_a_removal_that_stops_is_finished_by_the_next_run(node, output_root, base):
    old = output_base(output_root, "a", 9, GIB)
    fake = base / "bin"
    fake.mkdir()
    (fake / "rm").write_text(
        f'#!/bin/sh\ncase "$*" in *{old}*) /bin/rm -rf {old}/server; exit 1 ;; esac\n'
        'exec /bin/rm "$@"\n'
    )
    (fake / "rm").chmod(0o755)
    env = dict(node["env"], PATH=f"{fake}:{os.environ['PATH']}")
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert f"failed: {old}" in result.stdout
    assert "Removed: 1.0 GiB" not in result.stdout
    assert (old / "README").exists()
    result = run(node, "--apply")
    assert not old.exists(), result.stdout


def test_symlinks_in_the_output_root_are_not_followed(node, output_root, base):
    target = output_base(base / "outside", "a", 90)
    link = output_root / ("b" * 32)
    link.symlink_to(target, target_is_directory=True)
    old = output_base(output_root, "c", 90)
    (old / "install").symlink_to(target, target_is_directory=True)
    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert not old.exists() and link.is_symlink()
    assert (target / "external" / "repo" / "source").exists()


def test_output_base_server_symlink_and_fifo_are_kept_without_hanging(
    node, output_root, base
):
    sym_server = output_base(output_root, "a", 90)
    shutil.rmtree(sym_server / "server")
    outside = base / "outside-server"
    outside.mkdir()
    (sym_server / "server").symlink_to(outside, target_is_directory=True)

    sym_pid = output_base(output_root, "b", 90)
    outside_pid = write(base / "outside-pid")
    outside_pid.write_text("999999999\n")
    (sym_pid / "server" / "server.pid.txt").symlink_to(outside_pid)

    fifo_pid = output_base(output_root, "c", 90)
    os.mkfifo(fifo_pid / "server" / "server.pid.txt")

    result = run(node, "--apply")
    assert result.returncode == 0, result.stderr
    assert sym_server.exists() and sym_pid.exists() and fifo_pid.exists()
    assert result.stdout.count("keep (lock or server unreadable)") == 3


def test_large_bazel_output_days_does_not_overflow(node, output_root):
    fresh = output_base(output_root, "a", 1, 100)
    result = run(node, "--apply", "--bazel-output-days", "200000")
    assert result.returncode == 0, result.stderr
    assert fresh.exists(), result.stdout


def test_output_base_without_lock_creates_lock_before_removal(node, output_root, base):
    # Without a lock file initially, apply creates and locks `lock` before rm runs.
    path = write(output_root / ("a" * 32) / "README").parent
    (path / "README").write_text(BAZEL_README)
    age(path, 9 * DAY)
    seen = base / "lock-seen"
    fake = base / "bin"
    fake.mkdir()
    (fake / "rm").write_text(
        f'#!/bin/sh\nif [ -f "{path}/lock" ]; then echo yes >"{seen}"; fi\n'
        'exec /bin/rm "$@"\n'
    )
    (fake / "rm").chmod(0o755)
    env = dict(node["env"], PATH=f"{fake}:{os.environ['PATH']}")
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert not path.exists(), result.stdout
    assert seen.read_text().strip() == "yes"


@pytest.mark.parametrize(
    "case", ["link", "home", "holds home", "relative", "missing", "other owner"]
)
def test_unsafe_output_roots_are_refused(node, base, case):
    env = dict(node["env"])
    root = base / "outputs"
    path = str(root)
    if case == "link":
        path = str(base / "link")
        (base / "link").symlink_to(root, target_is_directory=True)
    elif case == "home":
        root = node["home"]
        path = str(root)
    elif case == "holds home":
        root = node["home"].parent
        path = str(root)
    elif case == "relative":
        path = os.path.relpath(root)
    elif case == "missing":
        path = str(base / "missing")
    else:
        # A stat program that names another owner stands in for chown.
        (base / "bin").mkdir()
        (base / "bin" / "stat").write_text(
            '#!/bin/sh\ncase "$*" in *%u*outputs) echo 4242; exit ;; esac\n'
            f'exec {shutil.which("stat")} "$@"\n'
        )
        (base / "bin" / "stat").chmod(0o755)
        env["PATH"] = f"{base / 'bin'}:{env['PATH']}"
    old = output_base(root, "a", 90)
    for suffix in ("", "/"):
        env["BAZEL_OUTPUT_USER_ROOT"] = path + suffix
        result = run(node, "--apply", "--bazel-output-max-gib", "0", env=env)
        assert result.returncode == 0, result.stderr
        assert old.exists()
        assert (
            f"Bazel output bases {path}: skipped (missing, a symlink" in result.stdout
        )


OLD = "00000000-0000-4000-8000-00000000000a"
FRESH = "00000000-0000-4000-8000-00000000000b"
RECENT = "00000000-0000-4000-8000-00000000000c"
HELD = "00000000-0000-4000-8000-00000000000d"
LINK = "00000000-0000-4000-8000-00000000000e"


def scratch_node(node):
    root = node["tmp"] / f"claude-{os.geteuid()}"
    project = root / "-home-op-repo"
    old = old_tree(project / OLD, hours=5 * 24)
    fresh = old_tree(project / FRESH, hours=5 * 24)
    write(fresh / "scratchpad" / "new")
    recent = old_tree(project / RECENT, hours=2 * 24)
    return root, project, old, fresh, recent


def test_idle_session_directories_go(node):
    root, project, old, fresh, recent = scratch_node(node)
    held = old_tree(project / HELD, hours=5 * 24)
    (project / LINK).symlink_to(held)
    top = write(root / "loose-file", old=10 * DAY)
    # Not session directories: other trees in the root, a project name
    # without the leading -, and a session name that is not a UUID.
    others = [
        old_tree(root / "bundled-skills" / "2.1.329", hours=10 * 24),
        old_tree(root / "venv" / "lib", hours=10 * 24),
        old_tree(root / "plain" / OLD, hours=10 * 24),
        old_tree(project / "scratch", hours=10 * 24),
    ]
    holder = subprocess.Popen(
        [sys.executable, "-c", "import time; time.sleep(60)"], cwd=held
    )
    try:
        time.sleep(0.3)
        dry = run(node)
        result = run(node, "--apply")
    finally:
        holder.kill()
        holder.wait()
    assert dry.returncode == 0, dry.stderr
    assert "Session directories" in dry.stdout and ": 1, " in dry.stdout
    assert result.returncode == 0, result.stderr
    assert sorted(p.name for p in project.iterdir()) == sorted(
        [FRESH, RECENT, HELD, LINK, "scratch"]
    )
    assert top.exists()
    assert all(other.exists() for other in others)
    assert "keep (in use)" in result.stdout


def test_scratch_days_option(node):
    _, project, old, fresh, recent = scratch_node(node)
    result = run(node, "--apply", "--scratch-days", "1")
    assert result.returncode == 0, result.stderr
    assert sorted(p.name for p in project.iterdir()) == [FRESH]


@pytest.mark.parametrize("value", ["{home}", "{parent}", "missing"])
def test_unsafe_session_roots_are_skipped(node, base, value):
    root = {
        "{home}": str(node["home"]),
        "{parent}": str(node["home"].parent),
        "missing": str(base / "missing"),
    }[value]
    old_tree(node["home"] / "-proj" / OLD, hours=10 * 24)
    env = dict(node["env"], GC_SCRATCH_DIR=root)
    result = run(node, "--apply", env=env)
    assert result.returncode == 0, result.stderr
    assert "Session directories" in result.stdout and "skipped" in result.stdout
    assert (node["home"] / "-proj" / OLD).exists()


def test_hourly_scratch_cleanup(node):
    _, project, old, fresh, legacy = scratch_node(node)
    module = write(old / "pkg/mod/example@v1/go.mod")
    module.chmod(0o444)
    module.parent.chmod(0o555)
    for path in [old, *old.rglob("*")]:
        age(path, 25 * 3600)
    held = old_tree(project / HELD, hours=25)
    unfinished = old_tree(project / LINK, hours=25)
    output = output_base(node["home"] / "outputs", "a", 90)
    state = node["home"] / "state"
    completed = state / "completed"
    completed.mkdir(parents=True)
    record = runpy.run_path(str(SCRIPT.with_name("scratch-lifecycle.py")))["record"]
    for session in (old, fresh, held, unfinished):
        record({"session_id": session.name, "hook_event_name": "SessionEnd"}, completed)
    record({"session_id": legacy.name, "hook_event_name": "SessionStart"}, completed)
    cutover = runpy.run_path(str(SCRIPT.with_name("scratch-lifecycle.py")))["cutover"]
    cutover(completed)
    record(
        {"session_id": unfinished.name, "hook_event_name": "SessionStart"}, completed
    )
    with pytest.raises(FileExistsError):
        cutover(completed)
    observer, worker = socket.socketpair()
    with observer, worker, (held / "base/1/relfile").open():
        observer.sendall(b"clear\nclear\n")
        result = subprocess.run(
            ["bash", str(SCRIPT), "--apply", "--scratch-only", "--scratch-days", "1"],
            env=dict(
                node["env"],
                STATE_DIRECTORY=str(state),
                BAZEL_OUTPUT_USER_ROOT=str(output.parent),
                SCRATCH_OBSERVER_FD=str(worker.fileno()),
            ),
            pass_fds=(worker.fileno(),),
            capture_output=True,
            text=True,
            timeout=60,
        )
        worker.close()
        assert result.returncode == 0, result.stderr
        assert set(observer.makefile("rb").read().splitlines()) == {
            os.fsencode(old),
            os.fsencode(legacy),
        }
    assert not legacy.exists()
    assert unfinished.exists()
    assert not old.exists(), result.stdout
    assert held.exists() and fresh.exists()
    assert (node["home"] / ".cache/go-build/ab/old-a").exists()
    assert output.exists() and "Bazel output bases" not in result.stdout


def test_host_observer_requires_readable_descriptors(node):
    busy = runpy.run_path(str(SCRIPT.with_name("scratch-observer.py")))["busy"]
    proc = node["tmp"] / "proc"
    (proc / "123/task/123/fd").mkdir(parents=True)
    (proc / "123/maps").touch()
    fd = proc / "123/task/456/fd"
    fd.mkdir(parents=True)
    session = node["tmp"] / "scratch"
    (fd / "4").symlink_to(session / "held-file")
    assert busy(os.fsencode(session), proc)
    # With mode 0400 the scan can list the descriptors, but not read them.
    for path, mode in ((fd, 0), (fd, 0o400), (proc / "123/maps", 0)):
        path.chmod(mode)
        try:
            with pytest.raises(PermissionError):
                busy(os.fsencode(session), proc)
        finally:
            path.chmod(0o700)


@pytest.mark.parametrize(
    "listings,used",
    [
        ([["1", "456", "123"]], True),
        ([["1", "123"], ["1", "124"], ["1", "456"]], True),
        ([["1", "123"], ["1", "124"], ["1"]], False),
    ],
    ids=["in-the-first-listing", "started-by-one-that-ended", "idle"],
)
def test_host_observer_reads_every_process(tmp_path, monkeypatch, listings, used):
    """Process 456 uses path, 1 works next to it, and 123 and 124 ended unread."""
    busy = runpy.run_path(str(SCRIPT.with_name("scratch-observer.py")))["busy"]
    proc, session = tmp_path / "proc", tmp_path / "scratch"
    for pid, cwd in (("1", tmp_path / "scratch-2"), ("456", session)):
        (proc / pid / "task" / pid / "fd").mkdir(parents=True)
        (proc / pid / "task" / pid / "cwd").symlink_to(cwd)
        (proc / pid / "maps").touch()
    listdir = os.listdir
    monkeypatch.setattr(
        os, "listdir", lambda path: listings.pop(0) if path == proc else listdir(path)
    )
    assert busy(os.fsencode(session), proc) is used
    assert not listings


def test_host_observer_gives_up_on_endless_new_processes(tmp_path, monkeypatch):
    busy = runpy.run_path(str(SCRIPT.with_name("scratch-observer.py")))["busy"]
    pids = map(str, range(1, 10_000))
    monkeypatch.setattr(os, "listdir", lambda path: [next(pids)])
    with pytest.raises(OSError, match="faster than the scan"):
        busy(b"/nowhere", tmp_path)


@pytest.mark.parametrize("step", ["maps", "task", "fd", "cwd"])
def test_host_observer_ignores_a_process_that_ends(tmp_path, monkeypatch, step):
    """Linux can answer ESRCH at each step when the process ends in it."""
    busy = runpy.run_path(str(SCRIPT.with_name("scratch-observer.py")))["busy"]
    proc = tmp_path / "proc"
    proc.mkdir()
    with subprocess.Popen(["sleep", "60"]) as process:
        (proc / str(process.pid)).symlink_to(f"/proc/{process.pid}")

        def ending(call):
            def ended(path, *mode):
                result = call(path, *mode)
                if os.path.basename(path) == os.fsencode(step):
                    process.kill()
                    process.wait()
                    if step != "maps":  # Its next read gives a real ESRCH.
                        raise ProcessLookupError(path)
                return result

            return ended

        monkeypatch.setitem(busy.__globals__, "open", ending(open))
        monkeypatch.setattr(os, "listdir", ending(os.listdir))
        monkeypatch.setattr(os, "readlink", ending(os.readlink))
        try:
            assert busy(os.fsencode(tmp_path), proc) is False
            assert process.returncode is not None, "the scan never reached the step"
        finally:
            process.kill()


@pytest.mark.parametrize("step", ["fd", "cwd"])
def test_host_observer_reads_the_other_threads(tmp_path, monkeypatch, step):
    busy = runpy.run_path(str(SCRIPT.with_name("scratch-observer.py")))["busy"]
    proc, session = tmp_path / "proc", tmp_path / "scratch"
    for thread in ("123", "456"):
        (proc / "123/task" / thread / "fd").mkdir(parents=True)
        (proc / "123/task" / thread / "cwd").symlink_to(session)
    (proc / "123/maps").touch()
    ended = []

    def ending(call):
        def first_thread_ends(path):
            if not ended and os.path.basename(path) == os.fsencode(step):
                ended.append(path)
                raise ProcessLookupError(path)
            return call(path)

        return first_thread_ends

    monkeypatch.setattr(os, "listdir", ending(os.listdir))
    monkeypatch.setattr(os, "readlink", ending(os.readlink))
    assert busy(os.fsencode(session), proc)
    assert ended


def test_host_observer_keeps_closed_descriptor_mapping(tmp_path):
    import mmap

    busy = runpy.run_path(str(SCRIPT.with_name("scratch-observer.py")))["busy"]
    session = tmp_path / "session"
    session.mkdir()
    data = write(session / "mapped")
    with data.open("rb") as stream:
        mapping = mmap.mmap(stream.fileno(), 0, access=mmap.ACCESS_READ)
    with mapping:
        proc = tmp_path / "proc"
        (proc / "123/task/123/fd").mkdir(parents=True)
        (proc / "123/maps").write_bytes(Path("/proc/self/maps").read_bytes())
        assert busy(os.fsencode(session), proc)
