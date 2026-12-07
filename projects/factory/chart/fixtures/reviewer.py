import shutil


def command(chart, values, work, overrides=None, enable=True, variant=None):
    if variant:
        copy = work / variant
        if not copy.exists():
            shutil.copytree(chart, copy)
            if variant == "without_reviewer":
                for template in (copy / "templates").glob("reviewer*.yaml"):
                    template.unlink()
            elif variant == "empty_policy":
                for role in ("coder", "planner", "triage"):
                    (copy / (role + ".acceptance.txt")).write_bytes(b"")
            else:
                raise ValueError(variant)
        chart = copy
    args = [
        "template",
        "factory",
        str(chart),
        "-n",
        "kagent",
        "-f",
        str(values),
        # The Discord bot is chart_test.py's; these renders leave it out.
        "--set",
        "discord.agent.enabled=false",
        "--set",
        "discord.bridge.enabled=false",
        "--set",
        "discord.backfill.enabled=false",
        "--set",
        "discord.operator.enabled=false",
        "--set",
        "discord.serverAgents.homelab.enabled=false",
        "--set",
        "discord.serverAgents.unsafe.enabled=false",
        "--set",
        "discord.unsafe.enabled=false",
        # Goal reasons need the connector, which many renders turn off; the
        # tests that cover them opt in with an override.
        "--set",
        "reviewer.goalReasons.enabled=false",
        # The reaper's pod access covers the two real pool namespaces; these
        # tests rename namespaces, so they leave autoscaling to its own tests.
        "--set",
        "agents.codex.autoscaling.enabled=false",
        "--set",
        "agents.reviewer.autoscaling.enabled=false",
        # The deploy values run the scheduled planner and its Claude relay
        # (HOME-40); planner_test.py covers them.
        "--set",
        "planner.enabled=false",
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
        # reviewer's arbiter block (HOME-1445). --set-json, so a test's own
        # block replaces the empty one.
        "--set",
        "arbiter.enabled=false",
        "--set-json",
        "reviewer.arbiter={}",
        # The receiver needs Cilium, which some renders turn off;
        # chart_test.py covers it.
        "--set",
        "githubReceiver.enabled=false",
        # The deploy values give each agent the Workers AI route (HOME-1458);
        # these tests start from the chart's default egress. --set-json, so
        # a test's own override replaces it.
        "--set-json",
        'agents.codex.egress=["github-git"]',
        "--set-json",
        'agents.reviewer.egress=["github-git"]',
    ]
    if enable:
        args += [
            "--set",
            "reviewer.enabled=true",
            "--set",
            "kagent.rbac.namespaces={kagent,factory-r-homelab,factory-r-homelab-review}",
        ]
    else:
        args += ["--set", "reviewer.enabled=false"]
    for override in overrides or []:
        # JSON lists and objects; Helm's own list syntax is {a,b}.
        value = override.split("=", 1)[1]
        json_value = value.startswith("[") or value.startswith('{"')
        args += ["--set-json" if json_value else "--set", override]
    return args
