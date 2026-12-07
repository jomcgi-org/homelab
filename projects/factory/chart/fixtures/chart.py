"""Construct the chart-default and repository-binding fixture commands."""

import yaml


def expand(deploy, args, kwargs, chart):
    if args and isinstance(args[0], list):
        servers = deploy["discord"]["serverAgents"]["homelab"]["mcpServers"]
        item = deploy["broker"]["githubApp"]["itemPath"] + "-test"
        args[0] = [
            arg.replace("{next_server}", str(len(servers))).replace("{test_item}", item)
            for arg in args[0]
        ]
    return args, kwargs


def command(chart, values, work, overrides=None, binding=True, variant=None):
    if variant:
        config = yaml.safe_load(values.read_text())
        if variant in ("no_toolchain", "no_memory"):
            for repo in config["repositories"]:
                repo.pop(variant.removeprefix("no_"), None)
        elif variant == "generic_memory":
            repo = config["repositories"][0]
            repo.pop("memory")
            repo["mcpServers"] = [
                {
                    "name": "memory",
                    "url": "http://store/mcp",
                    "secret": "store-key",
                    "tools": ["search"],
                }
            ]
        elif variant == "numeric_ids":
            config["githubReceiver"] = {
                "enabled": True,
                "webhookItem": "example",
                "repositoryIds": [847803371, "123"],
                "image": {"digest": "sha256:" + "1" * 64},
            }
        else:
            raise ValueError(variant)
        values = work / "custom-values.yaml"
        values.write_text(yaml.safe_dump(config))
    argv = [
        "template",
        "factory",
        str(chart),
        "--namespace",
        "kagent",
        "--include-crds",
        "--values",
        str(values),
    ]
    if not binding:
        defaults_file = work / "defaults.yaml"
        defaults_file.write_text(
            yaml.safe_dump({"postgres": yaml.safe_load(values.read_text())["postgres"]})
        )
        argv[argv.index(str(values))] = str(defaults_file)
    else:
        # These tests describe the factory without its reviewer, which
        # reviewer_test.py covers, or the Discord bot, which the discord
        # tests below turn on.
        argv += [
            "--set",
            "reviewer.enabled=false",
            "--set",
            "discord.agent.enabled=false",
            "--set",
            "discord.bridge.enabled=false",
            "--set",
            "discord.backfill.enabled=false",
            "--set",
            "discord.operator.enabled=false",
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
            "--set",
            "discord.serverAgents.homelab.enabled=false",
            "--set",
            "discord.serverAgents.homelab.servers=own",
            "--set",
            "discord.serverAgents.unsafe.enabled=false",
            "--set",
            "discord.unsafe.enabled=false",
            "--set",
            "discord.bridge.policy.users=all",
            "--set",
            "kagent.rbac.namespaces={kagent,factory-r-homelab}",
            # factory-observe's ci_log read (HOME-566) is on in deploy
            # values; the ci_log tests turn it on.
            "--set",
            "observe.buildbuddy.enabled=false",
            "--set",
            "observe.repositoryReads.homelab=false",
            # The scheduled planner and its Claude relay (HOME-40) need the
            # reviewer, which these tests turn off; planner_test.py and
            # reviewer_test.py cover them.
            "--set",
            "planner.enabled=false",
            "--set",
            "broker.claude.enabled=false",
            # The deploy values give the coder the Workers AI route
            # (HOME-1458); these tests start from the chart's default egress.
            # --set-json, so a test's own override replaces it.
            "--set-json",
            'agents.codex.egress=["github-git"]',
        ]
    for override in overrides or []:
        # "string:" sets the value as a string (helm --set-string).
        if override.startswith("string:"):
            argv += ["--set-string", override.removeprefix("string:")]
        else:
            argv += ["--set", override]
    return argv
