import shutil

import yaml

_DB = [
    {
        "matchLabels": {
            "k8s:io.kubernetes.pod.namespace": "factory-db",
            "cnpg.io/cluster": "factory-db",
        }
    }
]
# The deploy values with the connector on, as the follow-up enablement sets
# them.
_ENABLE_VALUES = {
    "itsaplan": {"enabled": True, "database": {"endpoints": _DB}},
    "kagent": {
        "config": {"server": {"auth": {"serviceAccount": {"authority": "factory"}}}}
    },
    "connector": {
        "enabled": True,
        "bindings": {
            "homelab": {
                "itsaplanProject": "HOME",
                "agents": ["task-agent"],
            }
        },
        "database": {"endpoints": _DB},
    },
}


def expand(deploy, args, kwargs, chart):
    default_item = "connector.buildbuddy.itemPath={chart_default}"
    if args and default_item in args[0]:
        defaults = yaml.safe_load((chart / "values.yaml").read_text())
        item = defaults["connector"]["buildbuddy"]["itemPath"]
        args[0] = [arg.replace("{chart_default}", item) for arg in args[0]]
    return args, kwargs


def command(
    chart,
    values,
    work,
    overrides=None,
    enable=True,
    schedule=None,
    raw=None,
    without_templates=False,
):
    if without_templates:
        bare = work / "bare-connector"
        if not bare.exists():
            shutil.copytree(chart, bare)
            for name in ("connector", "connector-network-policy", "connector-status"):
                (bare / "templates" / (name + ".yaml")).unlink()
        chart = bare
    base = [
        "template",
        "factory",
        str(chart),
        "--namespace",
        "kagent",
        "--values",
        str(values),
    ]
    if raw is not None:
        return base + raw
    if schedule is not None:
        override = work / "schedules.yaml"
        override.write_text(
            yaml.safe_dump({"connector": {"plannerSchedules": [schedule]}})
        )
        return base + ["--values", str(override)]
    enable_file = work / "enable.yaml"
    enable_file.write_text(yaml.safe_dump(_ENABLE_VALUES))
    args = ["--values", str(enable_file)] if enable else []
    # The deploy values run the scheduled planner and its Claude relay
    # (HOME-40); planner_test.py covers them, and they would hide the
    # connector checks below that turn a dependency off.
    args += [
        "--set",
        "planner.enabled=false",
        "--set",
        "agents.reviewer.harness=codex",
        "--set",
        "agents.reviewer.model=gpt-6.2-sol",
        "--set",
        "reviewer.harnessImage=",
        "--set",
        "broker.claude.enabled=false",
        "--set",
        "discord.explorer.enabled=false",
        "--set",
        "intsecAudit.enabled=false",
        "--set",
        "intsecTriage.enabled=false",
        "--set",
        "fable.enabled=false",
        # arbiter_test.py renders the deploy values' Arbiter and the
        # reviewer's arbiter block (HOME-1445).
        "--set",
        "arbiter.enabled=false",
        "--set-json",
        "reviewer.arbiter={}",
        # factory-observe's ci_log key (HOME-566); chart_test.py covers it.
        "--set",
        "observe.buildbuddy.enabled=false",
        # The fallback pr-checks trigger's key (HOME-1370); ci_kick_test.py
        # covers it.
        "--set",
        "ciKick.enabled=false",
    ]
    for override in overrides or []:
        args += ["--set", override]
    return base + args
