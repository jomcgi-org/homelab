"""Render Argo CD Application sources available in one repository revision."""

import json
from pathlib import Path
import subprocess
import sys


def local_path(root, path):
    path = path.resolve()
    if not path.is_relative_to(root):
        raise ValueError("source outside the checkout")
    return path


def commands(root, app, spec, name, helm, kustomize):
    sources = spec.get("sources", [spec.get("source", {})])
    refs = {
        "$" + src["ref"]: root
        for src in sources
        if "ref" in src
        and src.get("repoURL", "").removesuffix(".git")
        == "https://github.com/jomcgi-org/homelab"
        and src.get("targetRevision") in ("HEAD", "main")
    }
    for src in sources:
        options = src.get("helm", {})
        values = options.get("valueFiles", [])
        if "chart" in src:
            project = app.parent
            if project.name == "deploy":
                project = project.parent
            directory = project / "chart"
            deploy_values = project / "deploy/values.yaml"
            if "sources" in spec:
                if src.get("repoURL") != "ghcr.io/jomcgi/homelab/charts":
                    raise ValueError("external registry chart")
                if any(k in options for k in ("valuesObject", "values", "parameters")):
                    raise ValueError("inline Helm overrides")
                matches = [
                    path.parent
                    for path in (root / "projects").rglob("Chart.yaml")
                    if "charts" not in path.relative_to(root).parts
                    and f"name: {src['chart']}" in path.read_text().splitlines()
                ]
                if len(matches) != 1:
                    raise ValueError("published chart source missing or ambiguous")
                directory = matches[0]
            elif (
                not deploy_values.is_file() or not (directory / "Chart.yaml").is_file()
            ):
                raise ValueError("local chart or deploy/values.yaml missing")
            if not values and deploy_values.is_file():
                values = [str(deploy_values)]
        elif "path" in src:
            if (
                src.get("repoURL", "").removesuffix(".git")
                != "https://github.com/jomcgi-org/homelab"
            ):
                raise ValueError("external source")
            directory = local_path(root, root / src["path"])
            if (directory / "kustomization.yaml").is_file():
                yield [kustomize, "build", directory]
                continue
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
                        continue
                raise ValueError("no supported local manifests at source path")
        elif "$" + src.get("ref", "") in refs:
            continue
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
        yield cmd


def main():
    root, output = map(Path, sys.argv[1:3])
    helm, kustomize, yq = sys.argv[3:]
    rendered = skipped = 0
    for app in sorted((root / "projects").rglob("application.yaml")):
        if "charts" in app.relative_to(root).parts:
            continue
        document = json.loads(subprocess.check_output([yq, "-o=json", ".", app]))
        name = document["metadata"]["name"]
        if Path(name).name != name:
            raise ValueError("invalid application name")
        dest = output / f"{name}.yaml"
        try:
            steps = list(commands(root, app, document["spec"], name, helm, kustomize))
            if not steps:
                raise ValueError("no manifest source")
            with dest.open("wb") as stream:
                for index, step in enumerate(steps):
                    if index:
                        stream.write(b"\n---\n")
                        stream.flush()
                    subprocess.run(step, stdout=stream, check=True)
        except (ValueError, subprocess.CalledProcessError) as error:
            dest.unlink(missing_ok=True)
            print(f"  SKIP {name} ({error})")
            skipped += 1
        else:
            rendered += 1
    print(f"  {rendered} rendered, {skipped} skipped")


if __name__ == "__main__":
    main()
