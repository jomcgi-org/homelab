"""Check the off-cluster R2 backup mirror chart, Garage grants, and policy."""

import calendar
import importlib.util
import json
import os
import re
import shutil
import subprocess
import textwrap
import time
from pathlib import Path

import pytest
import yaml

CHART = Path(__file__).resolve().parent
PLATFORM = CHART.parents[1]
NS = "k8s:io.kubernetes.pod.namespace"


def helm_template(release, chart, *args):
    helm = (
        str(Path(os.environ["HELM_BIN"]).resolve())
        if "HELM_BIN" in os.environ
        else "helm"
    )
    return subprocess.run(
        [helm, "template", release, str(chart), "-n", release, *args],
        capture_output=True,
        text=True,
    )


def render(*extra_args):
    return helm_template(
        "backup-mirror", CHART, "-f", str(CHART / "values.yaml"), *extra_args
    )


def render_docs(*extra_args):
    result = render(*extra_args)
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def load_values():
    return yaml.safe_load((CHART / "values.yaml").read_text())


def load_garage_init():
    spec = importlib.util.spec_from_file_location(
        "garage_init", PLATFORM / "garage/resources/garage_init.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def garage_writers():
    """The Secret with the key that can write to each bucket."""
    return {
        bucket: f"{namespace}/{secret}"
        for bucket, namespace, secret, *access in load_garage_init().GRANTS
        if not access
    }


# The scripts call the real rclone through this program. It logs each call and turns
# each S3 remote into a directory, so that a test can read and damage the files. The
# list of the bucket BAD_LIST ends with an error, after the objects that came first.
# R2 refuses what the bucket lock and the limits of the token forbid. ANSWERS changes the
# answer, and null lets the command through.
RCLONE = """
import json, os, subprocess, sys
env = dict(os.environ)
with open(env["CALLS"], "a") as log:
    log.write(json.dumps({"args": sys.argv[1:], "env": env}) + "\\n")
for key, value in os.environ.items():
    if key.startswith("RCLONE_CONFIG_") and key.endswith("_TYPE") and value == "s3":
        name = key.removesuffix("_TYPE")
        env[name + "_TYPE"] = "alias"
        env[name + "_REMOTE"] = env["R2" if name.endswith("_R2") else "GARAGE"]
if "lsf" in sys.argv and sys.argv[-1] == env.get("BAD_LIST"):
    subprocess.run([env["REAL_RCLONE"], *sys.argv[1:]], env=env)
    sys.exit(1)
answers = {"deletefile": "ObjectLockedByBucketPolicy", "R2:factory-public": "AccessDenied"}
for word, code in {**answers, **json.loads(env.get("ANSWERS", "{}"))}.items():
    if word in sys.argv and code:
        sys.exit(f"Failed: api error {code}: refused")
os.execve(env["REAL_RCLONE"], ["rclone", *sys.argv[1:]], env)
"""
DATE = """
import os, sys
assert sys.argv[1:] == ["-u", "+%Y%m%dT%H%M%S"], sys.argv
print(os.environ["NOW"])
"""
# op holds one item, and kubectl holds the Secrets.
OP = """
import json, os, sys
item = json.loads(os.environ["ITEM"])
assert sys.argv[1:5] == ["item", "get", item["item"], "--vault"], sys.argv
assert sys.argv[5:7] == [item["vault"], "--fields"], sys.argv
assert sys.argv[8:] == ["--reveal"], sys.argv
print(item["fields"][sys.argv[7].removeprefix("label=")])
"""
KUBECTL = """
import base64, sys
if sys.argv[1:] == ["-n", "garage", "port-forward", "svc/garage", "3900"]:
    sys.exit()
namespace, name, path = sys.argv[2], sys.argv[5], sys.argv[7]
assert sys.argv[1:] == ["-n", namespace, "get", "secret", name, "-o", path], sys.argv
field = path.removeprefix("jsonpath={.data.").removesuffix("}")
print(base64.b64encode(f"{namespace}/{name}/{field}".encode()).decode(), end="")
"""
MARKER = b"plain text of a backup"
MINUTE, HOUR, DAY = 60, 3600, 86400
# The names of two Garages in R2: the time when each one made the first bucket.
LOST, REBUILT = "20261114T103321", "20270102T080910"
# The start time of a run.
FIRST = "20261224T040002"


def offsite_item():
    """The fields of the 1Password item, as the operator puts them in the Secret."""
    return {
        "access-key-id": "example-key",
        "secret-access-key": "example-secret",
        "s3-api-endpoint": "https://" + load_values()["r2"]["host"],
        "crypt-password": "example-password",
        "crypt-salt": "example-salt",
    }


def mirror_job():
    """The container's command, and its environment with each Secret filled in."""
    values = load_values()
    secrets = {values["r2"]["secretName"]: offsite_item()}
    for source in values["sources"]:
        secrets[source["secretName"]] = {
            "AWS_ACCESS_KEY_ID": "example-reader",
            "AWS_SECRET_ACCESS_KEY": "example-reader-secret",
            "AWS_ENDPOINT_URL": "http://garage.example:3900",
            "AWS_REGION": "garage",
            "BUCKET": source["bucket"],
        }
    (cronjob,) = [doc for doc in render_docs() if doc["kind"] == "CronJob"]
    pod = cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    (container,) = pod["containers"]
    env = {}
    for var in container["env"]:
        if "value" in var:
            env[var["name"]] = var["value"]
        else:
            ref = var["valueFrom"]["secretKeyRef"]
            env[var["name"]] = secrets[ref["name"]][ref["key"]]
    return container["command"], env


def write(path, age, data=MARKER):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(data)
    changed = time.time() - age
    os.utime(path, (changed, changed))


def damage(path):
    data = path.read_bytes()
    write(path, HOUR, data[:-1] + bytes([data[-1] ^ 1]))


def tree(root):
    """Each file below root, by its relative path."""
    return {
        str(path.relative_to(root)): path.read_bytes()
        for path in sorted(root.rglob("*"))
        if path.is_file()
    }


def readme_blocks(language):
    """The code blocks of README.md in this language."""
    readme = (CHART.parent / "README.md").read_text()
    blocks = re.findall(rf"^ *```{language}\n(.*?)^ *```$", readme, re.S | re.M)
    return [textwrap.dedent(block) for block in blocks]


def readme_block(language, text):
    """The code block of README.md in this language that holds the text."""
    (block,) = [block for block in readme_blocks(language) if text in block]
    return block


def cluster_spec(directory):
    """The database Cluster in this directory of projects/factory."""
    path = PLATFORM.parents[1] / "factory" / directory / "resources/cluster.yaml"
    docs = yaml.safe_load_all(path.read_text())
    (spec,) = [doc["spec"] for doc in docs if doc["kind"] == "Cluster"]
    return spec


class Lab:
    """Garage and R2 as directories. Each source holds one base backup."""

    def __init__(self, root):
        self.root, self.garage, self.made = root, root / "garage", LOST
        self.r2 = root / "r2" / load_values()["r2"]["bucket"]
        self.r2.mkdir(parents=True)
        (root / "bin").mkdir()
        programs = {"rclone": RCLONE, "date": DATE, "op": OP, "kubectl": KUBECTL}
        for name, body in programs.items():
            program = root / "bin" / name
            program.write_text(f"#!{shutil.which('python3')}\n{body}")
            program.chmod(0o755)
        for source in load_values()["sources"]:
            self.put(source, "base/1/data.tar.gz", HOUR)

    def held(self, source):
        return self.garage / source["bucket"] / f"{source['name']}-v1"

    def put(self, source, name, age, data=MARKER):
        write(self.held(source) / name, age, data)

    def rebuild(self):
        """A new Garage. It holds the first backups of empty databases."""
        shutil.rmtree(self.garage)
        self.made = REBUILT
        for source in load_values()["sources"]:
            self.put(source, "base/2/data.tar.gz", HOUR)

    def copies(self, source):
        return self.r2 / self.made / source["prefix"] / f"{source['name']}-v1"

    def run(self, command, env):
        """The result of the command, and the calls of rclone."""
        log = self.root / "calls.jsonl"
        log.write_text("")
        env = {
            **env,
            "PATH": f"{self.root / 'bin'}:{os.environ['PATH']}",
            "TMPDIR": str(self.root),
            "TZ": "UTC",
            "CALLS": str(log),
            "GARAGE": str(self.garage),
            "R2": str(self.r2.parent),
            "REAL_RCLONE": str(
                Path(os.environ.get("RCLONE_BIN") or shutil.which("rclone")).resolve()
            ),
        }
        result = subprocess.run(
            command, env=env, cwd=CHART.parent, capture_output=True, text=True
        )
        calls = [json.loads(line) for line in log.read_text().splitlines()]
        # rclone can reveal an obscured password.
        obscured = {
            value
            for call in calls
            for name, value in call["env"].items()
            if name.startswith("RCLONE_CONFIG_OFFSITE_PASSWORD")
        }
        for value in {*offsite_item().values(), *obscured}:
            assert value not in result.stdout + result.stderr
        return result, calls

    def job(self, now=FIRST, **changes):
        # Garage makes the buckets one after the other. rclone gives the time of a
        # bucket as the time of its directory.
        made = calendar.timegm(time.strptime(self.made, "%Y%m%dT%H%M%S"))
        for number, source in enumerate(load_values()["sources"]):
            if (bucket := self.garage / source["bucket"]).exists():
                os.utime(bucket, (made + number, made + number))
        command, env = mirror_job()
        return self.run(command, {**env, "NOW": now, **changes})

    def offsite(self, *args, fields=None, **env):
        return self.operator(["./offsite.sh", *args], fields, **env)

    def operator(self, command, fields=None, **env):
        """Run a command as the person who has the 1Password item."""
        values = load_values()["onepassword"]
        item = {
            "item": values["item"],
            "vault": values["vault"],
            "fields": {**offsite_item(), **(fields or {})},
        }
        return self.run(command, {"ITEM": json.dumps(item), **env})


@pytest.fixture
def lab(tmp_path):
    return Lab(tmp_path)


def copied(garage, base, now=FIRST):
    """The names in R2 after a good run, when each source holds this one backup."""
    return {
        f"{garage}/{source['prefix']}/{source['name']}-v1/base/{base}/data.tar.gz.bin"
        for source in load_values()["sources"]
    } | {f"{garage}/lock-test/{now}.bin"}


def test_mirror_copies_each_source_encrypted(lab):
    sources = load_values()["sources"]
    lab.put(sources[0], "wals/2.gz", 10 * MINUTE)
    result, calls = lab.job()
    assert result.returncode == 0, result.stderr
    # The WAL file waits for the next run.
    assert set(tree(lab.r2)) == copied(LOST, 1)
    for data in tree(lab.r2).values():
        assert MARKER not in data
    # A directory hides a missing flag here: it has only one time for each file, and
    # Garage deletes nothing during this run.
    for call in calls:
        assert call["args"][:3] == ["--config", "/dev/null", "--s3-no-check-bucket"]
        by_age = {"--min-age", "--max-age"} & set(call["args"])
        assert not by_age or "--use-server-modtime" in call["args"]
        assert "check" not in call["args"] or "--one-way" in call["args"]
    assert [call["args"][3] for call in calls] == [
        *("obscure", "obscure", "lsf", "rcat"),
        *("lsf", "copy", "check", "delete") * len(sources),
        *("lsf", "deletefile", "lsf", "delete"),
    ]


def test_a_good_run_deletes_only_old_copies_that_garage_does_not_hold(lab):
    source = load_values()["sources"][0]
    lab.put(source, "wals/held.gz", 20 * DAY)
    for name, age in {"base/0/data.tar.gz": 15 * DAY, "wals/1.gz": 13 * DAY}.items():
        write(lab.copies(source) / f"{name}.bin", age)
    result, _ = lab.job()
    assert result.returncode == 0, result.stderr
    assert set(tree(lab.copies(source))) == {
        "base/1/data.tar.gz.bin",
        "wals/1.gz.bin",
        "wals/held.gz.bin",
    }


def test_a_rebuilt_cluster_cannot_delete_the_copies_of_the_lost_one(lab):
    """Its job has the same keys when a restore of etcd brought them back."""
    result, _ = lab.job()
    assert result.returncode == 0, result.stderr
    lost = tree(lab.r2)
    for name, data in lost.items():
        write(lab.r2 / name, 15 * DAY, data)
    lab.rebuild()
    result, _ = lab.job()
    assert result.returncode == 0, result.stderr
    copies = tree(lab.r2)
    assert {name: copies.pop(name) for name in lost} == lost
    assert set(copies) == copied(REBUILT, 2)


def test_the_job_changes_nothing_in_r2_without_the_name_of_its_directory(lab):
    """Without a name, it would delete old copies of each Garage."""
    write(lab.r2 / LOST / "temporal-db/temporal-db-v1/base/0/data.tar.gz.bin", 15 * DAY)
    before = tree(lab.r2)
    # Garage shows a key only the buckets that the key can use.
    shutil.rmtree(lab.garage / load_values()["sources"][0]["bucket"])
    result, _ = lab.job()
    assert result.returncode == 1
    assert "cannot read when Garage made factory-db-backups" in result.stderr
    assert tree(lab.r2) == before


@pytest.mark.parametrize(
    "fault",
    [
        "changed object",
        "damaged copy",
        "no base backup",
        "empty bucket",
        "unfinished list",
    ],
)
def test_a_fault_fails_the_job_and_keeps_every_copy_of_its_source(lab, fault):
    sources = load_values()["sources"]
    faulty, others = sources[1], [sources[0], *sources[2:]]
    changes = {}
    result, _ = lab.job()
    assert result.returncode == 0, result.stderr
    for source in sources:
        write(lab.copies(source) / "base/0/data.tar.gz.bin", 15 * DAY)
    if fault == "changed object":
        lab.put(faulty, "base/1/data.tar.gz", HOUR, MARKER.upper())
    elif fault == "damaged copy":
        damage(lab.copies(faulty) / "base/1/data.tar.gz.bin")
    elif fault == "unfinished list":
        changes["BAD_LIST"] = f"SRC1:{faulty['bucket']}"
    else:
        (lab.held(faulty) / "base/1/data.tar.gz").unlink()
    if fault == "no base backup":
        lab.put(faulty, "wals/1.gz", HOUR)
    before = tree(lab.copies(faulty))
    result, _ = lab.job(**changes)
    assert result.returncode == 1
    failures = re.findall(r"^mirror failed for (.*)$", result.stderr, re.M)
    assert failures == [faulty["name"]]
    assert tree(lab.copies(faulty)) == before
    for source in others:
        assert set(tree(lab.copies(source))) == {"base/1/data.tar.gz.bin"}


@pytest.mark.parametrize(
    ("command", "answer"),
    [
        ("deletefile", None),
        ("deletefile", "InternalError"),
        ("R2:factory-public", None),
        ("R2:factory-public", "InternalError"),
        ("rcat", "InternalError"),
    ],
)
def test_a_failed_lock_test_fails_the_job_but_not_the_copies(lab, command, answer):
    """Nothing else shows that the lock is missing, or that the token is too wide."""
    (lab.r2.parent / "factory-public").mkdir()
    # The object of an earlier run. Without it, a failed write also fails the last command.
    write(lab.r2 / LOST / "lock-test/20261223T040001.bin", DAY)
    result, _ = lab.job(ANSWERS=json.dumps({command: answer}))
    assert result.returncode == 1
    if answer:
        assert f"api error {answer}" in result.stderr
    else:
        assert re.search(rf"^R2 did not refuse: .*{command}", result.stderr, re.M)
    backups = {name for name in copied(LOST, 1) if "lock-test" not in name}
    assert backups <= set(tree(lab.r2))


def test_the_lock_must_hold_the_oldest_object_of_12_days(lab):
    """A new object alone cannot show that the lock is too short."""
    probes = lab.r2 / LOST / "lock-test"
    for day, age in {"09": 15, "11": 13, "13": 11, "14": 10}.items():
        write(probes / f"202612{day}T040001.bin", age * DAY)
    result, calls = lab.job()
    assert result.returncode == 0, result.stderr
    (tried,) = [call["args"][-1] for call in calls if "deletefile" in call["args"]]
    assert tried == f"OFFSITE:{LOST}/lock-test/20261213T040001"
    # The last command deletes the ones that the lock does not hold any more.
    names = {"20261211T040001", "20261213T040001", "20261214T040001", FIRST}
    assert set(tree(probes)) == {f"{name}.bin" for name in names}


@pytest.mark.parametrize("name", ["CRYPT_PASSWORD", "CRYPT_SALT"])
def test_mirror_copies_nothing_without_a_password(lab, name):
    result, calls = lab.job(**{name: ""})
    assert result.returncode != 0
    assert calls == []


def test_mirror_refuses_an_endpoint_outside_the_network_policy(lab):
    endpoint = "https://other.r2.cloudflarestorage.com"
    result, calls = lab.job(RCLONE_CONFIG_R2_ENDPOINT=endpoint)
    assert result.returncode == 1
    assert calls == []


def readme_commands(text, **names):
    """The commands of README.md that hold the text, with each <name> filled in."""
    commands = readme_block("sh", text)
    for name, value in names.items():
        assert f"<{name}>" in commands
        commands = commands.replace(f"<{name}>", value)
    assert not re.search(r"<\w+>", commands)
    return ["sh", "-c", commands]


def test_readme_puts_each_name_to_fill_in_between_quotes():
    """A shell reads an unquoted <garage> as a redirection."""
    blocks = readme_blocks("sh")
    assert any("<garage>" in block for block in blocks)
    for block in blocks:
        assert "<" not in re.sub(r'"[^"\n]*"', "", block)


ARCHIVE = "home-assistant/home-assistant-20261222T033001Z.tar.gz"


@pytest.fixture
def backups(lab):
    """The files in Garage when the first cluster is lost, after their copy to R2.
    The cluster is rebuilt, and its own job has run."""
    database, *_, files = load_values()["sources"]
    lab.put(database, "base/1/backup.info", HOUR)
    lab.put(database, "wals/1.gz", HOUR, MARKER * 1000)
    write(lab.garage / files["bucket"] / ARCHIVE, HOUR)
    held = tree(lab.garage)
    for rebuild in (lambda: None, lab.rebuild):
        rebuild()
        result, _ = lab.job()
        assert result.returncode == 0, result.stderr
    return held


def test_readme_restores_the_lost_cluster_from_r2(lab, backups):
    """This test does steps 3, 4, 6 and 8 in this order."""
    new = tree(lab.garage)
    writers = garage_writers()

    def step(text, key="", **names):
        command = readme_commands(text, garage=LOST, **names)
        result, calls = lab.operator(command, GARAGE_KEY_FROM=key)
        assert result.returncode == 0, result.stderr
        return result.stdout.split(), calls[-1]["env"]

    shown, _ = step("--include backup.info")
    base = "factory-db/factory-db-v1/base/1/backup.info"
    assert shown == [f"{LOST}/", f"{REBUILT}/", base]

    bucket = "factory-db-backups"
    shown, env = step("port-forward")
    assert shown == ["1/"]
    key = f"{writers[bucket]}/AWS_ACCESS_KEY_ID"
    assert env["RCLONE_CONFIG_GARAGE_ACCESS_KEY_ID"] == key
    restored = {
        name.replace("/factory-db-v1/", "/from-r2/"): data
        for name, data in backups.items()
        if name.startswith(f"{bucket}/")
    }
    assert tree(lab.garage) == {**new, **restored}

    bucket = "home-assistant-backups"
    shown, env = step("archive=", time="20261222T033001Z")
    assert ARCHIVE in shown
    key = f"{writers[bucket]}/AWS_ACCESS_KEY_ID"
    assert env["RCLONE_CONFIG_GARAGE_ACCESS_KEY_ID"] == key
    new[f"{bucket}/{ARCHIVE}"] = backups[f"{bucket}/{ARCHIVE}"]
    assert tree(lab.garage) == {**new, **restored}

    copies = tree(lab.r2)
    step("purge", key="factory-db/factory-db-s3")
    assert tree(lab.garage) == new
    assert tree(lab.r2) == {
        name: data for name, data in copies.items() if name.startswith(REBUILT)
    }


def test_a_recovery_waits_until_each_file_arrived(lab, backups):
    """It starts when it finds a backup.info, and ends at the first missing WAL file."""
    damage(lab.r2 / LOST / "factory-db/factory-db-v1/wals/1.gz.bin")
    result, _ = lab.operator(readme_commands("port-forward", garage=LOST))
    assert result.returncode != 0
    assert set(tree(lab.garage / "factory-db-backups/from-r2")) == {
        "base/1/data.tar.gz"
    }


def test_offsite_script_has_the_settings_of_the_job(lab):
    """The directories cannot show a wrong endpoint or key."""

    def remote(call, name):
        prefix = f"RCLONE_CONFIG_{name}_"
        return {k: v for k, v in call["env"].items() if k.startswith(prefix)}

    result, mirror = lab.job()
    assert result.returncode == 0, result.stderr
    result, calls = lab.offsite("lsf", "OFFSITE:", GARAGE_KEY_FROM="space/name")
    assert result.returncode == 0, result.stderr
    assert remote(calls[-1], "R2") == remote(mirror[-1], "R2")
    expected = {
        key.replace("_SRC0_", "_GARAGE_"): value
        for key, value in remote(mirror[-1], "SRC0").items()
    }
    expected["RCLONE_CONFIG_GARAGE_ENDPOINT"] = "http://localhost:3900"
    for field in ("ACCESS_KEY_ID", "SECRET_ACCESS_KEY"):
        expected[f"RCLONE_CONFIG_GARAGE_{field}"] = f"space/name/AWS_{field}"
    assert remote(calls[-1], "GARAGE") == expected

    # The key in 1Password works from the home address only.
    other = {
        "RCLONE_CONFIG_R2_ACCESS_KEY_ID": "example-read-key",
        "RCLONE_CONFIG_R2_SECRET_ACCESS_KEY": "example-read-secret",
    }
    result, away = lab.offsite("lsf", "OFFSITE:", **other)
    assert result.returncode == 0, result.stderr
    assert remote(away[-1], "R2") == {**remote(mirror[-1], "R2"), **other}


@pytest.mark.parametrize("name", offsite_item())
def test_offsite_script_needs_each_field(lab, name):
    result, calls = lab.offsite("lsf", "OFFSITE:", fields={name: ""})
    assert result.returncode != 0
    assert calls == []


def test_readme_recovery_changes_only_the_directories_of_a_database():
    change = yaml.safe_load(readme_block("yaml", "barmanObjectName"))["spec"]
    cluster = cluster_spec("db")
    (old,), (new,) = cluster["plugins"], change["plugins"]
    assert change["bootstrap"] == {
        "recovery": {"source": "from-r2", **cluster["bootstrap"]["initdb"]}
    }
    source = {**old["parameters"], "serverName": "from-r2"}
    assert change["externalClusters"] == [
        {"name": "from-r2", "plugin": {"name": old["name"], "parameters": source}}
    ]
    lost, rebuilt = (plugin["parameters"].pop("serverName") for plugin in (old, new))
    assert new == old
    assert len({lost, rebuilt, "from-r2"}) == 3
    assert f'/{lost}"\n' in readme_block("sh", "port-forward")

    # README.md gives the names of temporal-db in a sentence.
    text = " ".join((CHART.parent / "README.md").read_text().split())
    (names,) = re.findall(
        r"Its store is `(\S+)`, and its new `serverName` is `(\S+)`", text
    )
    (old,) = cluster_spec("temporal-db")["plugins"]
    assert names[0] == old["parameters"]["barmanObjectName"]
    assert len({names[1], old["parameters"]["serverName"], "from-r2"}) == 3


def test_readme_recovery_of_authentik_reads_the_copied_backups(tmp_path):
    """The chart takes no database or owner from its other values for a recovery."""
    chart = PLATFORM / "authentik/chart"
    values = yaml.safe_load(readme_block("yaml", "barmanObjectStore"))
    backup = yaml.safe_load((chart / "values-factory.yaml").read_text())["cnpg"][
        "backup"
    ]
    (origin,) = values["cnpg"]["externalClusters"]
    for name in ("destinationPath", "endpointURL"):
        assert origin["barmanObjectStore"][name] is None
        origin["barmanObjectStore"][name] = backup[name]
    recovery = tmp_path / "recovery.yaml"
    recovery.write_text(yaml.safe_dump(values))

    def cluster(*files):
        files = [chart / "values.yaml", chart / "values-factory.yaml", *files]
        args = [arg for file in files for arg in ("-f", str(file))]
        only = ("--show-only", "templates/cnpg-cluster.yaml")
        result = helm_template("authentik", chart, *args, *only)
        assert result.returncode == 0, result.stderr
        return yaml.safe_load(result.stdout)["spec"]

    normal, recovered = cluster(), cluster(recovery)
    assert recovered["bootstrap"] == {
        "recovery": {"source": "from-r2", **normal["bootstrap"]["initdb"]}
    }
    (source,) = recovered["externalClusters"]
    assert source["name"] == "from-r2"
    store = normal["backup"]["barmanObjectStore"]
    old = store.pop("serverName")
    del store["wal"], store["data"]
    assert source["barmanObjectStore"] == {**store, "serverName": "from-r2"}
    new = recovered["backup"]["barmanObjectStore"]["serverName"]
    assert len({old, new, "from-r2"}) == 3


def test_staged_render_is_suspended_and_restricted():
    docs = render_docs("--set", "suspend=true", "--set", "onepassword.enabled=false")
    assert not any(doc["kind"] == "OnePasswordItem" for doc in docs)

    (cronjob,) = [doc for doc in docs if doc["kind"] == "CronJob"]
    assert cronjob["spec"]["suspend"] is True
    assert cronjob["spec"]["concurrencyPolicy"] == "Forbid"
    # Each day: Garage deletes the WAL files of a database after 3 days.
    assert re.fullmatch(r"\d+ \d+ \* \* \*", cronjob["spec"]["schedule"])

    pod = cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}

    (container,) = pod["containers"]
    assert "@sha256:" in container["image"]
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }


def test_unsuspended_without_onepassword_fails_closed():
    result = render("--set", "suspend=false", "--set", "onepassword.enabled=false")
    assert result.returncode != 0
    assert "onepassword.enabled must be true" in result.stderr


def test_active_render_uses_admitted_onepassword_item():
    docs = render_docs("--set", "suspend=false", "--set", "onepassword.enabled=true")
    values = load_values()
    (item,) = [doc for doc in docs if doc["kind"] == "OnePasswordItem"]
    assert item["metadata"]["name"] == values["r2"]["secretName"]
    assert item["metadata"]["namespace"] == "backup-mirror"
    expected_path = "/".join(
        [
            "vaults",
            values["onepassword"]["vault"],
            "items",
            values["onepassword"]["item"],
        ]
    )
    assert item["spec"]["itemPath"] == expected_path

    admission_docs = list(
        yaml.safe_load_all((PLATFORM / "onepassword/admission.yaml").read_text())
    )
    allow_cm = next(
        doc
        for doc in admission_docs
        if doc
        and doc["kind"] == "ConfigMap"
        and doc["metadata"]["name"] == "onepassword-allowed-items"
    )
    allowed = allow_cm["data"]["backup-mirror"].splitlines()
    assert expected_path in allowed


def test_garage_readonly_grants_and_secrets_match():
    docs = render_docs()
    values = load_values()
    garage = load_garage_init()
    app = yaml.safe_load((CHART.parent / "application.yaml").read_text())["spec"]

    expected_secrets = [source["secretName"] for source in values["sources"]]
    secrets = [doc for doc in docs if doc["kind"] == "Secret"]
    assert [s["metadata"]["name"] for s in secrets] == expected_secrets
    for secret in secrets:
        assert (
            secret["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
            == "Prune=false,Delete=false"
        )
        assert "data" not in secret and "stringData" not in secret

    (role,) = [doc for doc in docs if doc["kind"] == "Role"]
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": expected_secrets,
            "verbs": ["get", "update"],
        }
    ]
    (binding,) = [doc for doc in docs if doc["kind"] == "RoleBinding"]
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": "garage-init", "namespace": "garage"}
    ]

    expected_grants = [
        (source["bucket"], "backup-mirror", source["secretName"], "read")
        for source in values["sources"]
    ]
    actual_grants = [g for g in garage.GRANTS if g[1] == "backup-mirror"]
    assert actual_grants == expected_grants
    for source in values["sources"]:
        assert source["bucket"] in garage.BUCKETS
        assert {
            "kind": "Secret",
            "namespace": "backup-mirror",
            "name": source["secretName"],
            "jsonPointers": ["/data"],
        } in app["ignoreDifferences"]


def test_readme_names_the_key_that_can_write_to_each_bucket():
    """Restoring needs these names when nobody can look them up in a cluster."""
    text = (CHART.parent / "README.md").read_text()
    rows = [
        tuple(cell.strip(" `") for cell in line.split("|")[1:4])
        for line in text.splitlines()
        if line.lstrip().startswith("| `")
    ]
    writers = garage_writers()
    assert rows == [
        (source["prefix"], source["bucket"], writers[source["bucket"]])
        for source in load_values()["sources"]
    ]


def test_network_policies_allow_only_garage_r2_and_dns():
    docs = render_docs()
    values = load_values()
    (policy,) = [doc for doc in docs if doc["kind"] == "CiliumNetworkPolicy"]
    spec = policy["spec"]
    assert spec["enableDefaultDeny"] == {"ingress": True, "egress": True}
    assert "ingress" not in spec
    assert len(spec["egress"]) == 3

    dns_rule, garage_rule, r2_rule = spec["egress"]
    garage_fqdn = ".".join(["garage", "garage", "svc", "cluster.local"])
    assert dns_rule["toPorts"] == [
        {
            "ports": [{"port": "53", "protocol": "ANY"}],
            "rules": {
                "dns": [
                    {"matchName": values["r2"]["host"]},
                    {"matchName": garage_fqdn},
                ]
            },
        }
    ]
    assert garage_rule == {
        "toEndpoints": [
            {
                "matchLabels": {
                    NS: "garage",
                    "app.kubernetes.io/name": "garage",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "3900", "protocol": "TCP"}]}],
    }
    assert r2_rule == {
        "toFQDNs": [{"matchName": values["r2"]["host"]}],
        "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
    }

    garage_policies = list(
        yaml.safe_load_all(
            (PLATFORM / "garage/resources/network-policy.yaml").read_text()
        )
    )
    garage_policy = next(
        doc for doc in garage_policies if doc["metadata"]["name"] == "garage"
    )
    s3_rule = next(
        rule
        for rule in garage_policy["spec"]["ingress"]
        if {"port": "3900", "protocol": "TCP"} in rule["toPorts"][0]["ports"]
        and any(
            ep.get("matchLabels", {}).get(NS) == "backup-mirror"
            for ep in rule["fromEndpoints"]
        )
    )
    assert {
        "matchLabels": {
            NS: "backup-mirror",
            "app.kubernetes.io/name": "backup-mirror",
        }
    } in s3_rule["fromEndpoints"]
