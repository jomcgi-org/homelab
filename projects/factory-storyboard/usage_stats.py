"""Storyboard token metrics from the coder runs of the public issue set.

Input tokens include the cached ones, so a run uses its input plus its output
(projects/factory/token-usage.md). A run that lacks a count is unmeasured. It
joins no sum and no rate, and the stats count it, so it never reads as zero.
"""

from collections import defaultdict
from datetime import date, timedelta, timezone
import re

import github_source
from publisher import PUBLIC_PROJECTS
from t3_usage_source import UNKNOWN_MODEL, public_t3_model

# The store holds a run's model as free text. Only an ID in the style of
# gpt-6.2-sol or vendor/model:tag publishes. Each part starts with a letter and
# a dot needs a digit after it, so an IP address or a domain name has no match.
NAME = r"[A-Za-z](?:[A-Za-z0-9_-]|\.[0-9])*"
ISSUE_KEY = re.compile(r"[A-Z][A-Z0-9]*-[0-9]+")
MODEL_ID = re.compile(rf"(?:{NAME}/)?{NAME}(?::{NAME})?")


# invariant: HOME-1941-1
def measured(run):
    """True for a closed run with three counts that agree.

    An open run has no final total. Cached input above the input would
    publish a rate above 100%, which the site's reader rejects.
    """
    counts = [
        run["input_tokens"],
        run["cached_input_tokens"],
        run["output_tokens"],
    ]
    return (
        run["closed_at"] is not None
        and None not in counts
        and min(counts) >= 0
        and run["cached_input_tokens"] <= run["input_tokens"]
    )


# invariant: HOME-2761-1
def public_model(model):
    """The model ID of a run, or UNKNOWN_MODEL for any other text."""
    known = model and len(model) <= 64 and MODEL_ID.fullmatch(model)
    if (
        not known
        or ISSUE_KEY.search(model)
        or any(github_source.named_keys(project, model) for project in PUBLIC_PROJECTS)
    ):
        return UNKNOWN_MODEL
    return model


def week_of(day):
    return day - timedelta(days=day.weekday())


def usage_statistics(issues, extra_buckets=None):
    """Rows contain issue_key, merged_at and runs.

    A merged issue has a total only when it has a run and every run is
    measured. A run belongs to the week in which it closed, so the rate of a
    past week stays the same.

    extra_buckets holds the masked T3 usage of each day and model
    (t3_usage_source.py). It has no issue and no run, so it adds to the weeks
    and to the models only, and t3Tokens tells its part of them.
    """
    totals = []
    cached = defaultdict(int)
    read = defaultdict(int)
    models = defaultdict(int)
    measured_runs = unmeasured_runs = unmeasured_issues = 0
    for row in sorted(issues, key=lambda row: row["issue_key"]):
        total = 0
        complete = bool(row["runs"])
        for run in row["runs"]:
            if not measured(run):
                complete = False
                unmeasured_runs += run["closed_at"] is not None
                continue
            measured_runs += 1
            tokens = run["input_tokens"] + run["output_tokens"]
            total += tokens
            day = run["closed_at"].astimezone(timezone.utc).date()
            week = week_of(day)
            cached[week] += run["cached_input_tokens"]
            read[week] += run["input_tokens"]
            models[public_model(run["model"])] += tokens
        if row["merged_at"] is None:
            continue
        if complete:
            totals.append({"label": row["issue_key"], "value": total})
        else:
            unmeasured_issues += 1
    extra_tokens = 0
    # invariant: HOME-2750-1
    for bucket in extra_buckets or []:
        tokens = bucket["input_tokens"] + bucket["output_tokens"]
        week = week_of(date.fromisoformat(bucket["day"]))
        cached[week] += bucket["cached_input_tokens"]
        read[week] += bucket["input_tokens"]
        models[public_t3_model(bucket["model"])] += tokens
        extra_tokens += tokens

    def stat(label, value, unit):
        return {"label": label, "value": value, "unit": unit}

    stats = {
        "usageMeasuredRuns": stat("Runs with a token count", measured_runs, "runs"),
        "usageUnmeasuredRuns": stat(
            "Runs without a token count", unmeasured_runs, "runs"
        ),
        "usageUnmeasuredIssues": stat(
            "Merged issues without a token total", unmeasured_issues, "issues"
        ),
    }
    if extra_buckets:
        stats["t3Tokens"] = stat(
            "Tokens of T3 Code sessions on a workstation", extra_tokens, "tokens"
        )
    return stats, {
        "tokensPerShippedIssue": totals,
        # A week that read no input has no rate.
        "weeklyCacheHitRate": [
            {
                "label": f"Week of {week.isoformat()}",
                "value": 100 * cached[week] / read[week],
            }
            for week in sorted(read)
            if read[week]
        ],
        # The most used model first, and the runs without a known model last.
        "tokensByModel": [
            {"label": model, "value": tokens}
            for model, tokens in sorted(
                models.items(),
                key=lambda entry: (entry[0] == UNKNOWN_MODEL, -entry[1], entry[0]),
            )
        ],
    }
