"""ate_exporter.py: sandbox CPU counters stay monotonic as leaves come and go."""

import importlib.util
import shutil
from pathlib import Path

_SPEC = importlib.util.spec_from_file_location(
    "ate_exporter", Path(__file__).with_name("ate_exporter.py")
)
ate_exporter = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(ate_exporter)

UID = "0d156d8a-ae0a-4d33-a4e5-37ee3626b885"
SCOPE = (
    "kubepods.slice/kubepods-burstable.slice/"
    f"kubepods-burstable-pod{UID.replace('-', '_')}.slice/cri-containerd-abc.scope"
)


def leaf(root: Path, actor: str, periods: int, throttled: int) -> Path:
    path = root / SCOPE / f"{actor}-_sandbox"
    path.mkdir(parents=True, exist_ok=True)
    (path / "cpu.stat").write_text(
        f"usage_usec 10\nnr_periods {periods}\nnr_throttled {throttled}\nthrottled_usec 5\n"
    )
    return path


def values(text: str) -> dict[str, int]:
    out = {}
    for line in text.splitlines():
        name, value = line.split(" ")
        out[name] = int(value)
    return out


def test_counters_survive_a_deleted_and_a_reused_leaf(tmp_path: Path) -> None:
    periods = f'ate_sandbox_cpu_periods_total{{pod_uid="{UID}"}}'
    throttled = f'ate_sandbox_cpu_throttled_periods_total{{pod_uid="{UID}"}}'
    sandboxes = ate_exporter.Sandboxes(str(tmp_path))
    a = leaf(tmp_path, "a", 100, 10)
    leaf(tmp_path, "b", 50, 0)
    assert values(sandboxes.collect()) == {periods: 150, throttled: 10}
    # b grows, a is deleted: the total keeps a's history.
    shutil.rmtree(a)
    leaf(tmp_path, "b", 80, 4)
    assert values(sandboxes.collect()) == {periods: 180, throttled: 14}
    # A new leaf adds its history; a reused leaf with smaller values restarts.
    leaf(tmp_path, "c", 20, 1)
    leaf(tmp_path, "b", 5, 0)
    assert values(sandboxes.collect()) == {periods: 205, throttled: 15}


def test_a_pod_without_leaves_keeps_its_counters_until_it_goes(tmp_path: Path) -> None:
    sandboxes = ate_exporter.Sandboxes(str(tmp_path))
    a = leaf(tmp_path, "a", 100, 10)
    sandboxes.collect()
    shutil.rmtree(a)
    assert f'pod_uid="{UID}"' in sandboxes.collect()
    shutil.rmtree(tmp_path / "kubepods.slice")
    assert sandboxes.collect() == ""


def test_service_failure_overrides_previous_worker_success(tmp_path):
    previous = (
        "claude_scratch_removed_sessions 2\n"
        "claude_scratch_freed_bytes 100\n"
        "claude_scratch_cleanup_failed 0\n"
    )
    marker = tmp_path / "service-failed"
    marker.touch()
    assert ate_exporter.scratch_metrics(tmp_path) == "claude_scratch_cleanup_failed 1\n"
    (tmp_path / "cleanup.prom").write_text(previous)
    assert ate_exporter.scratch_metrics(tmp_path) == "claude_scratch_cleanup_failed 1\n"
    marker.unlink()
    assert ate_exporter.scratch_metrics(tmp_path) == previous
