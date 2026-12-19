# Python requirements

Third-party Python packages for the whole repo are declared in `//:pyproject.toml`
and locked with `uv` into `//:uv.lock`, which `rules_python`'s `pip.parse(uv_lock = ...)`
turns into the `@pip` hub in `MODULE.bazel`.

| File | Purpose | Edited by |
| --- | --- | --- |
| `//:pyproject.toml` (`dependencies`) | Runtime dependencies, loose constraints | hand |
| `//:pyproject.toml` (`[dependency-groups].dev`) | Test-only dependencies | hand |
| `//:pyproject.toml` (`[tool.uv].override-dependencies`) | Security floors forced onto transitive packages | hand |
| `//:uv.lock` | Pinned lock for everything; the input to `pip.parse` in `MODULE.bazel` | `update-python-requirements.sh` |

## Changing a dependency

1. Edit `pyproject.toml`.
2. Regenerate `uv.lock`:

   ```bash
   bazel/tools/format/update-python-requirements.sh
   ```

   It runs `bazel run @multitool//tools/uv -- lock --directory "$workspace" --no-build`.

3. Reference the package as `@pip//package_name`: underscores in Bazel,
   hyphens on PyPI. `requirement()` is not used in this repo.

The `Update Python requirements` pre-commit hook runs
`update-python-requirements-if-needed.sh`, which regenerates and stages `uv.lock`
when `uv lock --check` reports drift.

Drop an `override-dependencies` floor in `pyproject.toml` once the upstream
constraint floats past it.
