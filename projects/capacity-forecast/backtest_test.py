"""Backtest the pinned Timestral weights through the worker's own code.

A new model, library or worker must not make the 30-minute forecast worse. Each
case is a synthetic pod that starts one day before its first forecast. The test
scores the week after that.
"""

import os
import sys
from tempfile import TemporaryDirectory

import numpy as np

from worker import forecast_points, load_model

MIB = 1024**2
# The data has its own constants, so an edit to the worker cannot change it.
SLOT = 300
AHEAD = 6
DAY = 288
WEEK = 7 * DAY
SIZE = 2 * WEEK + AHEAD + 1
# The highest pinball loss in MiB, 3% above the loss of the pinned weights.
LIMITS = {"steady": 1.026, "drifting": 0.402, "daily": 0.672}


def noise(draw, memory, spread):
    """Return random use around zero. `memory` is the share of a deviation that is
    left after one slot."""
    values = [0]
    for change in draw.normal(0, spread * (1 - memory**2) ** 0.5, SIZE - 1):
        values.append(memory * values[-1] + change)
    return np.array(values)


def backtest(model, use):
    """Return the share of slots above the budget, and the pinball loss in MiB."""
    above = []
    # Every sixth slot, so that no two targets share a 30-minute change.
    for now in range(WEEK, 2 * WEEK, AHEAD):
        seen, actual = use[now - WEEK : now + 1], use[now + AHEAD]
        if np.isnan(seen[-1] + actual):
            continue
        samples = [(i * SLOT, str(v)) for i, v in enumerate(seen) if np.isfinite(v)]
        (budget,) = [
            point.budget
            for point in forecast_points(model, samples, WEEK * SLOT, ())
            if point.policy == "timestral" and point.horizon == AHEAD * SLOT
        ]
        above.append((actual - budget) / MIB)
    above = np.array(above)
    return np.mean(above > 0), np.mean(np.maximum(0.9 * above, -0.1 * above))


def main(config, weights):
    shard_status = os.environ.get("TEST_SHARD_STATUS_FILE")
    if shard_status:
        with open(shard_status, "a", encoding="utf-8"):
            pass
    total_shards = int(os.environ.get("TEST_TOTAL_SHARDS", "1"))
    shard_index = int(os.environ.get("TEST_SHARD_INDEX", "0"))
    if total_shards < 1 or not (0 <= shard_index < total_shards):
        raise ValueError(f"invalid shard {shard_index}/{total_shards}")

    with TemporaryDirectory() as folder:
        os.symlink(os.path.abspath(config), f"{folder}/config.json")
        os.symlink(os.path.abspath(weights), f"{folder}/model.safetensors")
        os.environ["TIMESTRAL_MODEL_DIR"] = folder
        model = load_model()

    draw = np.random.default_rng(1933)
    day = np.sin(np.arange(SIZE) * 2 * np.pi / DAY)
    cases = {
        "steady": noise(draw, 0.95, 8),
        "drifting": noise(draw, 0.999, 20),
        "daily": 40 * day + noise(draw, 0.9, 4),
    }
    worse = []
    for index, (name, use) in enumerate(cases.items()):
        # Whole pages around 400 MiB, and one sample in 20 is missing.
        # Advance the RNG for every case so sharded runs score identical series.
        use = np.round((400 + use) * 256) * 4096
        use[draw.random(SIZE) < 0.05] = np.nan
        use[: WEEK - DAY] = np.nan
        if index % total_shards != shard_index:
            continue
        exceeded, loss = backtest(model, use)
        print(f"{name}: loss {loss:.3f} MiB, use above {exceeded:.1%} of budgets")
        if not loss <= LIMITS[name]:
            worse.append(name)
    assert not worse, worse


if __name__ == "__main__":
    main(*sys.argv[1:])
