import yaml


def command(chart, values, work, active, draining):
    repositories = yaml.safe_load(values.read_text())["repositories"]
    repositories[0].update(pool=active, drainPools=[draining])
    overlay = work / "repositories.yaml"
    overlay.write_text(yaml.safe_dump({"repositories": repositories}))
    return [
        "template",
        "factory",
        str(chart),
        "-n",
        "kagent",
        "-f",
        str(values),
        "-f",
        str(overlay),
    ]
