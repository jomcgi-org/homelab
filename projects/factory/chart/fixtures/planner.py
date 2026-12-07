import json

import yaml

_NS = "factory-r-homelab-planner"
_NAMESPACES = [
    "kagent",
    "factory-r-homelab",
    "factory-r-homelab-review",
    "factory-discord-agent",
    "factory-discord-operator",
    "discord-1501965852042330302",
    "discord-unsafe",
    _NS,
]
_SCHEDULES = [
    {
        "name": "smoke",
        "namespace": "homelab:smoke",
        "ceiling": "backlog",
        "minInterval": "1h",
        "cooldown": "24h",
        "perRun": 2,
        "issueTitle": "Smoke finding",
        "instructions": "Check the cited fixture.",
        "cron": "0 6 * * *",
        "prompt": "Read docs/agents/scheduled-agents.md and report one fixture finding.",
    },
    {
        # No cron and no prompt: reviewed for filing only, never scheduled.
        "name": "documentation-drift",
        "namespace": "homelab:docs",
        "ceiling": "delegate",
        "minInterval": "168h",
        "cooldown": "720h",
        "perRun": 2,
        "issueTitle": "Verify a stale homelab documentation claim",
        "instructions": "Check the cited claim.",
    },
]


def expand(deploy, args, kwargs, chart):
    recipe = kwargs.pop("from_values", None)
    if not recipe:
        return args, kwargs
    if recipe == "harness":
        planner = deploy["agents"]["planner"]
        agents = {"memory-audit": deploy["connector"]["plannerAgents"]["memory-audit"]}
        return [
            "agents.planner.harness=" + planner["harness"],
            "agents.planner.model=" + planner["model"],
            "planner.harnessImage=" + deploy["planner"]["harnessImage"],
            "connector.plannerAgents=" + json.dumps(agents),
        ], kwargs
    if recipe == "memory_audit":
        agents = {"memory-audit": deploy["connector"]["plannerAgents"]["memory-audit"]}
        return [
            "connector.plannerAgents=" + json.dumps(agents),
            "connector.plannerSchedules=[]",
        ], kwargs
    config = (
        yaml.safe_load((chart / "values.yaml").read_text())
        if recipe == "triage"
        else deploy
    )
    jobs = {job["name"]: job.copy() for job in config["connector"]["plannerSchedules"]}
    if recipe.startswith("delivery-metrics"):
        job = jobs["delivery-metrics"]
        if recipe.endswith("_unknown"):
            job["inputs"] = ["board"]
        if recipe.endswith("_partial"):
            del job["maxPerWeek"]
        schedules = [job]
    elif recipe == "retrospective":
        job = jobs["delivery-retrospective"]
        job.update(cron="1 * * * *", prompt="old configuration")
        schedules = [job, jobs["delivery-health"]]
    else:
        schedules = [jobs[recipe]]
    return ["connector.plannerSchedules=" + json.dumps(schedules), *args], kwargs


def command(chart, values, work, *sets, planner=True, schedules=True):
    args = [
        "template",
        "factory",
        str(chart),
        "-n",
        "kagent",
        "-f",
        str(values),
        # The deploy values run a Claude planner; these tests start from the
        # chart's Codex planner and turn Claude on where they need it.
        "--set",
        "agents.planner.harness=codex",
        "--set",
        "agents.planner.model=gpt-6-astra",
        "--set",
        "planner.harnessImage=",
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
        # fable_test.py renders the deploy values' Fable Agent and its
        # planner Agent entry.
        "--set",
        "fable.enabled=false",
        # arbiter_test.py renders the deploy values' Arbiter and the
        # reviewer's arbiter block (HOME-1445).
        "--set",
        "arbiter.enabled=false",
        "--set-json",
        "reviewer.arbiter={}",
        # --set-json, so a test's own --set-json map replaces it.
        "--set-json",
        "connector.plannerAgents=null",
        # The deploy values give each agent the Workers AI route (HOME-1458);
        # these tests start from the chart's default egress.
        "--set-json",
        'agents.codex.egress=["github-git"]',
        "--set-json",
        'agents.planner.egress=["github-git"]',
        "--set-json",
        'agents.reviewer.egress=["github-git"]',
        "--set",
        f"planner.enabled={str(planner).lower()}",
    ]
    # Off, the controller does not watch the planner namespace either.
    namespaces = _NAMESPACES if planner else [n for n in _NAMESPACES if n != _NS]
    args += ["--set-json", f"kagent.rbac.namespaces={json.dumps(namespaces)}"]
    if schedules:
        args += ["--set-json", f"connector.plannerSchedules={json.dumps(_SCHEDULES)}"]
    for override in sets:
        key, value = override.split("=", 1)
        args += ["--set-json" if value[:1] in '[{"' else "--set", override]
    return args
