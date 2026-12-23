"""Render Argo CD Application sources available in one repository revision."""

from concurrent.futures import ThreadPoolExecutor
from functools import cache
import json
from pathlib import Path
import subprocess
import sys
from tempfile import NamedTemporaryFile

# The CI runner has 8 CPUs.
WORKERS = 8
# Packaging stamps the image digest, so a chart may require one.
PREVIEW = json.dumps({"image": {"digest": "sha256:" + "0" * 64}}).encode()


def local_path(root, path):
    path = path.resolve()
    if not path.is_relative_to(root):
        raise ValueError("source outside the checkout")
    return path


def revision_available(src, checkout):
    revision = str(src.get("targetRevision", "HEAD"))
    if revision in ("HEAD", "main"):
        return True
    commit = subprocess.run(
        ["git", "rev-parse", "--verify", "--end-of-options", revision + "^{commit}"],
        capture_output=True,
        text=True,
    )
    return commit.returncode == 0 and commit.stdout.strip() == checkout


def local_refs(root, spec, checkout):
    sources = spec.get("sources", [spec.get("source", {})])
    return {
        "$" + src["ref"]: root
        for src in sources
        if "ref" in src
        and src.get("repoURL", "").removesuffix(".git")
        == "https://github.com/jomcgi-org/homelab"
        and revision_available(src, checkout)
    }


@cache
def charts(root):
    """Return the directory and the metadata lines of each chart in the checkout."""
    return [
        (path.parent, path.read_text().splitlines())
        for path in (root / "projects").rglob("Chart.yaml")
        if not {"charts", "testdata"}.intersection(path.relative_to(root).parts)
    ]


def commands(root, src, refs, spec, name, helm, kustomize, yq):
    options = src.get("helm", {})
    values = options.get("valueFiles", [])
    if "chart" in src:
        if src.get("repoURL") != "ghcr.io/jomcgi/homelab/charts":
            raise ValueError("external registry chart")
        if any(k in options for k in ("fileParameters", "parameters")):
            raise ValueError("inline Helm overrides")
        matches = [
            directory
            for directory, metadata in charts(root)
            if f"name: {src['chart']}" in metadata
        ]
        if len(matches) != 1:
            raise ValueError("published chart source missing or ambiguous")
        directory = matches[0]
    elif "path" in src:
        if (
            src.get("repoURL", "").removesuffix(".git")
            != "https://github.com/jomcgi-org/homelab"
        ):
            raise ValueError("external source")
        directory = local_path(root, root / src["path"])
        if (directory / "kustomization.yaml").is_file():
            yield [kustomize, "build", directory]
            return
        if not (directory / "Chart.yaml").is_file():
            if directory.is_dir() and not src.get("directory"):
                manifests = sorted(
                    path
                    for path in directory.iterdir()
                    if path.is_file() and path.suffix in {".yaml", ".yml", ".json"}
                )
                if manifests:
                    for path in manifests:
                        yield ["cat", local_path(root, path)]
                    return
            raise ValueError("no supported local manifests at source path")
    elif "$" + src.get("ref", "") in refs:
        return
    else:
        raise ValueError("source unavailable offline")

    cmd = [
        helm,
        "template",
        options.get("releaseName", name),
        directory,
        "--namespace",
        spec["destination"].get("namespace", "default"),
    ]
    defaults = directory / "values.yaml"
    if "chart" in src and defaults.is_file():
        digest = subprocess.check_output([yq, "-o=json", ".image.digest", defaults])
        if json.loads(digest) == "":
            # Packaging stamps this digest. Use a preview value below Argo overrides.
            cmd.extend(["--values", "/dev/stdin"])
    for value in values:
        first, _, rest = value.partition("/")
        if first.startswith("$") and first not in refs:
            raise ValueError("external values reference")
        path = local_path(
            root, refs[first] / rest if first in refs else directory / value
        )
        if path.is_file():
            cmd.extend(["--values", path])
        elif not options.get("ignoreMissingValueFiles"):
            raise ValueError(f"missing values file {value}")
    if "valuesObject" in options or "values" in options:
        with NamedTemporaryFile(mode="w") as inline:
            inline.write(
                json.dumps(options["valuesObject"])
                if "valuesObject" in options
                else options["values"]
            )
            inline.flush()
            yield [*cmd, "--values", inline.name]
    else:
        yield cmd


def applications(root, yq, pool):
    paths = [
        path
        for path in sorted((root / "projects").rglob("*application*.yaml"))
        if "charts" not in path.relative_to(root).parts
    ]
    for documents in pool.map(
        lambda path: subprocess.check_output([yq, "-o=json", "-I=0", ".", path]), paths
    ):
        for line in documents.splitlines():
            document = json.loads(line)
            if isinstance(document, dict) and document.get("kind") == "Application":
                yield document


def run(step, log):
    """Return a tool's output, and keep its messages with its Application."""
    done = subprocess.run(step, input=PREVIEW, capture_output=True)
    log.extend(done.stderr.decode(errors="replace").splitlines())
    done.check_returncode()
    return done.stdout


def render(document, root, checkout, helm, kustomize, yq):
    """Return the name, the files by file name and the log of one Application."""
    name = document["metadata"]["name"]
    if Path(name).name != name:
        raise ValueError("invalid application name")
    files = {}
    log = []
    spec = document["spec"]
    refs = local_refs(root, spec, checkout)
    gaps = []
    project_name = f"{name} (project deploy values)"
    project_gaps = []
    project_previews = []
    parts = []
    pins = []
    for src in spec.get("sources", [spec.get("source", {})]):
        if "chart" in src and "targetRevision" in src:
            pins.append(f"{src['repoURL']}/{src['chart']}@{src['targetRevision']}")
        elif "path" in src or "ref" in src:
            location = src["path"] if "path" in src else "$" + src["ref"]
            pins.append(
                f"{src.get('repoURL')}/{location}@{src.get('targetRevision', 'HEAD')}"
            )
        try:
            if "chart" not in src and not revision_available(src, checkout):
                raise ValueError(
                    f"Git revision {src.get('targetRevision')} unavailable"
                )
            for step in commands(root, src, refs, spec, name, helm, kustomize, yq):
                parts.append(run(step, log))
                if "chart" in src and not src.get("helm", {}).get("valueFiles"):
                    deploy = step[3].parent / "deploy" / "values.yaml"
                    if deploy.is_file():
                        try:
                            args = [
                                *step[:4],
                                "--values",
                                local_path(root, deploy),
                                *step[4:],
                            ]
                            project_previews.append(run(args, log))
                        except (ValueError, subprocess.CalledProcessError) as error:
                            reason = (
                                str(error)
                                if isinstance(error, ValueError)
                                else "render failed"
                            )
                            project_gaps.append(f"{src['chart']}: {reason}")
                            log.append(f"  SKIP {project_name} source ({error})")
        except (ValueError, subprocess.CalledProcessError) as error:
            gaps.append(
                str(error) if isinstance(error, ValueError) else "render failed"
            )
            log.append(f"  SKIP {name} source ({error})")
    for label, manifests, missing in (
        (name, parts, gaps),
        (project_name, project_previews, project_gaps),
    ):
        if missing or (label == name and not manifests):
            status = "partially rendered" if manifests else "skipped"
            files[f"{label}.coverage"] = (
                f"{label} {status} ({', '.join(missing) or 'no rendered source'})"
            ).encode()
        if manifests:
            files[f"{label}.yaml"] = b"\n---\n".join(manifests)
    if pins:
        files[f"{name}.pins"] = ("\n".join(pins) + "\n").encode()
    if not parts:
        log.append(f"  SKIP {name} (no rendered source)")
    return name, files, log


def main():
    root, output = map(Path, sys.argv[1:3])
    helm, kustomize, yq = sys.argv[3:6]
    checkout = sys.argv[6] if len(sys.argv) > 6 else ""
    rendered = skipped = 0
    charts(root)  # Walk the tree once, before the threads share the result.
    with ThreadPoolExecutor(WORKERS) as pool:
        # The results arrive in the order of the documents.
        for name, files, log in pool.map(
            lambda document: render(document, root, checkout, helm, kustomize, yq),
            applications(root, yq, pool),
        ):
            for line in log:
                print(line)
            for file_name, content in files.items():
                (output / file_name).write_bytes(content)
            if f"{name}.yaml" in files:
                rendered += 1
            else:
                skipped += 1
    print(f"  {rendered} rendered, {skipped} skipped")


if __name__ == "__main__":
    main()
