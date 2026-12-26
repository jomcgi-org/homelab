"""A short or repaired soak cannot supply acceptance evidence."""

from record import eligible


def test_soak():
    delta = dict(RSSBytes=0, Processes=0, Streams=0, Pending=0, Routes=0)
    soak = dict(
        Samples=[{}] * 1440,
        Complete=True,
        Mixed=True,
        Roll=[{"Ordinal": i} for i in (2, 1, 0)],
        Admits=86400,
        Settles=86400,
        Overages=17280,
        Delta=[delta] * 3,
    )
    result = dict(
        LiveAtEnd=2000,
        ElapsedS=86400,
        Protocols={
            "grpc": {"opened": 666},
            "sse": {"opened": 667},
            "websocket": {"opened": 667},
        },
        Soak=soak,
    )
    config = dict(Mode="soak", DurationS=86400, Streams=2000)
    report = dict(
        Schema="mesh-bench/v1",
        Passed=True,
        Config=config,
        Hardware=[{"Node": n} for n in range(3)],
        Results=[result],
    )
    assert eligible(report, 0)
    assert not eligible(report, 1)
    config["DurationS"] = 10
    assert not eligible(report, 0)
    config["DurationS"] = 86400
    delta["Processes"] = 1
    assert not eligible(report, 0)
