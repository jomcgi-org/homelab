"""Build and read compressed Helm results for a suite's parameterized cases."""

import hashlib
import json
import os
import runpy
import subprocess
import sys
import tempfile
from copy import deepcopy
from functools import cache
from pathlib import Path
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

import yaml


def _key(args, kwargs):
    request = json.dumps([args, kwargs], sort_keys=True, separators=(",", ":"))
    return hashlib.sha256(request.encode()).hexdigest()


def _run(command, helm):
    return subprocess.run([helm, *command], capture_output=True, text=True, check=False)


def _write(bundle, name, text):
    # Fixed timestamps make the archive reproducible.
    bundle.writestr(ZipInfo(name), text, compress_type=ZIP_DEFLATED)


def build(plan, catalog, chart, values, helm, output):
    builder = runpy.run_path(str(plan))
    config = yaml.safe_load(values.read_text())
    with tempfile.TemporaryDirectory() as directory, ZipFile(output, "w") as bundle:
        commands = {}
        index = {}
        for case in json.loads(catalog.read_text()):
            args = case.get("args", [])
            kwargs = case.get("kwargs", {})
            if "expand" in builder:
                args, kwargs = builder["expand"](config, args, kwargs, chart)
            key = _key(args, kwargs)
            argv = builder["command"](chart, values, Path(directory), *args, **kwargs)
            # A plan may reuse a temporary values filename with different contents.
            command_key = tuple(
                ("content", hashlib.sha256(Path(arg).read_bytes()).digest())
                if str(arg).startswith(directory + "/") and Path(arg).is_file()
                else str(arg)
                for arg in argv
            )
            if command_key not in commands:
                result = _run(argv, helm)
                commands[command_key] = key
                _write(
                    bundle,
                    key,
                    json.dumps([result.returncode, result.stdout, result.stderr]),
                )
            index[key] = commands[command_key]
        _write(bundle, "index.json", json.dumps(index, sort_keys=True))


class RenderCases:
    def __init__(self, suite):
        self.suite = suite

    @cache
    def _result(self, request):
        args, kwargs = json.loads(request)
        if path := os.environ.get("VALUE_TEST_BUNDLE"):
            key = _key(args, kwargs)
            with ZipFile(path) as bundle:
                index = json.loads(bundle.read("index.json"))
                if key not in index:
                    raise ValueError(
                        f"Missing Helm case in fixtures/{self.suite}.json: {request}"
                    )
                code, stdout, stderr = json.loads(bundle.read(index[key]))
            return subprocess.CompletedProcess(args, code, stdout, stderr)
        directory = Path(__file__).resolve().parent
        chart = directory.parent
        values = Path(
            os.environ.get("DEPLOY_VALUES", chart.parent / "deploy/values.yaml")
        )
        command = runpy.run_path(str(directory / (self.suite + ".py")))["command"]
        with tempfile.TemporaryDirectory() as work:
            argv = command(chart, values, Path(work), *args, **kwargs)
            return _run(argv, os.environ.get("HELM_BIN", "helm"))

    def result(self, *args, **kwargs):
        return self._result(json.dumps([args, kwargs], sort_keys=True))

    def stdout(self, *args, **kwargs):
        result = self.result(*args, **kwargs)
        if result.returncode:
            raise RuntimeError(result.stderr)
        return result.stdout

    @cache
    def _documents(self, request):
        result = self._result(request)
        if result.returncode:
            raise RuntimeError(result.stderr)
        loader = getattr(yaml, "CSafeLoader", yaml.SafeLoader)
        return [d for d in yaml.load_all(result.stdout, Loader=loader) if d]

    def documents(self, *args, **kwargs):
        return deepcopy(self._documents(json.dumps([args, kwargs], sort_keys=True)))


if __name__ == "__main__":
    plan, catalog, chart, values, helm, output = sys.argv[1:]
    build(Path(plan), Path(catalog), Path(chart), Path(values), helm, output)
