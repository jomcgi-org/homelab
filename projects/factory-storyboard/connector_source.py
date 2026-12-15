"""Read ownership-aware factory_v2 storyboard projections in one transaction.

Reads the five storyboard SQL views from ``factory_v2`` first (falling back to
legacy ``public`` views only when an issue is not owned by ``factory_v2``) and
enforces the HOME-392-1 INTSEC embargo so ``factory-intsec`` or non-HOME rows
never reach the public storyboard.
"""

INTSEC_ATESPACE = "factory-intsec"
ALLOWED_PROJECTS = frozenset({"HOME"})
PROJECTION_SCHEMAS = ("factory_v2", "public")
VIEWS = (
    "storyboard_delivery",
    "storyboard_prose_messages",
    "storyboard_pull_requests",
    "storyboard_reviews",
    "storyboard_run_usage",
)


def _is_allowed_project(project):
    return isinstance(project, str) and project in ALLOWED_PROJECTS


def _view_exists(cursor, schema, view):
    cursor.execute(
        "SELECT to_regclass(%s) IS NOT NULL AS ready",
        (f"{schema}.{view}",),
    )
    return bool(cursor.fetchone()["ready"])


def _has_column(cursor, relation, column):
    cursor.execute(
        """SELECT EXISTS (
            SELECT 1 FROM pg_catalog.pg_attribute
            WHERE attrelid = to_regclass(%s)
              AND attname = %s AND NOT attisdropped
        ) AS ready""",
        (relation, column),
    )
    return bool(cursor.fetchone()["ready"])


def _available_schemas(cursor, view):
    return [
        schema for schema in PROJECTION_SCHEMAS if _view_exists(cursor, schema, view)
    ]


def _embargo_sql(cursor, relation):
    """Build SQL predicates enforcing HOME-392-1 INTSEC embargo on a relation."""
    clauses = []
    if _has_column(cursor, relation, "atespace"):
        clauses.append("COALESCE(atespace, '') <> 'factory-intsec'")
    if _has_column(cursor, relation, "pool_namespace"):
        clauses.append("COALESCE(pool_namespace, '') <> 'factory-intsec'")
    if _has_column(cursor, relation, "withheld"):
        clauses.append("NOT COALESCE(withheld, FALSE)")
    if _has_column(cursor, relation, "issue_key"):
        clauses.append("SUBSTR(UPPER(COALESCE(issue_key, '')), 1, 5) = 'HOME-'")
    if not clauses:
        return ""
    return " AND " + " AND ".join(clauses)


def _is_embargoed_row(row):
    """Defense-in-depth Python check enforcing HOME-392-1 INTSEC embargo."""
    if not row:
        return False
    if row.get("atespace") == INTSEC_ATESPACE:
        return True
    if row.get("pool_namespace") == INTSEC_ATESPACE:
        return True
    if row.get("withheld"):
        return True
    issue_key = row.get("issue_key")
    if issue_key is not None and not str(issue_key).upper().startswith("HOME-"):
        return True
    return False


def issue_owner(cursor, project, issue_id):
    """Return the owning projection schema ('factory_v2' or 'public') for an issue."""
    if not _is_allowed_project(project):
        return None
    for schema in PROJECTION_SCHEMAS:
        if not _view_exists(cursor, schema, "storyboard_delivery"):
            continue
        relation = f"{schema}.storyboard_delivery"
        embargo = _embargo_sql(cursor, relation)
        cursor.execute(
            f"""SELECT EXISTS (
                SELECT 1 FROM {relation}
                WHERE itsaplan_project = %s AND issue_id = %s{embargo}
            ) AS owned""",
            (project, issue_id),
        )
        if cursor.fetchone()["owned"]:
            return schema
    return None


def _target_schema(cursor, view, project, issue_id, owner=None):
    if owner is not None:
        if owner not in PROJECTION_SCHEMAS:
            raise ValueError(f"unknown projection schema: {owner}")
        return owner if _view_exists(cursor, owner, view) else None
    schemas = _available_schemas(cursor, view)
    if not schemas:
        return None
    if len(schemas) == 1:
        return schemas[0]
    resolved = issue_owner(cursor, project, issue_id)
    if resolved in schemas:
        return resolved
    return schemas[0]


def revert_column_ready(cursor):
    schemas = _available_schemas(cursor, "storyboard_delivery")
    if not schemas:
        return False
    return all(
        _has_column(cursor, f"{schema}.storyboard_delivery", "reverted_at")
        for schema in schemas
    )


def delivery(cursor, project, issue_id, revert_ready, *, owner=None):
    if not _is_allowed_project(project):
        return None
    extra = ", reverted_at" if revert_ready else ""
    schemas = (
        [owner]
        if owner is not None
        else _available_schemas(cursor, "storyboard_delivery")
    )
    for schema in schemas:
        if owner is not None and not _view_exists(
            cursor, schema, "storyboard_delivery"
        ):
            return None
        relation = f"{schema}.storyboard_delivery"
        embargo = _embargo_sql(cursor, relation)
        cursor.execute(
            f"""SELECT issue_key, state, review_rounds, pr_number, merged_at{extra}
               FROM {relation}
               WHERE itsaplan_project = %s AND issue_id = %s{embargo}""",
            (project, issue_id),
        )
        row = cursor.fetchone()
        if row is not None and not _is_embargoed_row(row):
            return row
    return None


def session_messages(cursor, project, issue_id, *, owner=None):
    # HOME only, completed turns from the owning binding's non-INTSEC actors:
    # never factory-intsec turns (HOME-392-1).
    if not _is_allowed_project(project):
        return []
    schema = _target_schema(
        cursor, "storyboard_prose_messages", project, issue_id, owner=owner
    )
    if schema is None:
        return []
    relation = f"{schema}.storyboard_prose_messages"
    embargo = _embargo_sql(cursor, relation)
    cursor.execute(
        f"""SELECT session_id, task_id, finished_at, text
           FROM {relation}
           WHERE itsaplan_project = %s AND issue_id = %s{embargo}
           ORDER BY session_id, finished_at, task_id, journal_attempt, first_event""",
        (project, issue_id),
    )
    return [row for row in cursor.fetchall() if not _is_embargoed_row(row)]


def pull_requests(cursor, project, issue_id, *, owner=None):
    # HOME only. opened_at is NULL after a re-cut (HOME-756).
    if not _is_allowed_project(project):
        return []
    schema = _target_schema(
        cursor, "storyboard_pull_requests", project, issue_id, owner=owner
    )
    if schema is None:
        return []
    relation = f"{schema}.storyboard_pull_requests"
    embargo = _embargo_sql(cursor, relation)
    cursor.execute(
        f"""SELECT pr_number, title, opened_at
           FROM {relation}
           WHERE itsaplan_project = %s AND issue_id = %s{embargo}""",
        (project, issue_id),
    )
    return [row for row in cursor.fetchall() if not _is_embargoed_row(row)]


def reviews(cursor, project, issue_id, *, owner=None):
    # HOME only: the trusted reviewer check's verdict on each PR head, with
    # the owning review round when it completed (HOME-1074).
    if not _is_allowed_project(project):
        return []
    schema = _target_schema(
        cursor, "storyboard_reviews", project, issue_id, owner=owner
    )
    if schema is None:
        return []
    relation = f"{schema}.storyboard_reviews"
    embargo = _embargo_sql(cursor, relation)
    cursor.execute(
        f"""SELECT pr_number, head_sha, conclusion, title, summary, completed_at,
                  review_round
           FROM {relation}
           WHERE itsaplan_project = %s AND issue_id = %s{embargo}
           ORDER BY completed_at, head_sha""",
        (project, issue_id),
    )
    return [row for row in cursor.fetchall() if not _is_embargoed_row(row)]


def reviews_view_ready(cursor):
    # Ready when either factory_v2 or legacy public installs both views with
    # review_round (HOME-1038, HOME-1074).
    for schema in PROJECTION_SCHEMAS:
        if _view_exists(cursor, schema, "storyboard_pull_requests") and _has_column(
            cursor, f"{schema}.storyboard_reviews", "review_round"
        ):
            return True
    return False


def messages_view_ready(cursor):
    # Fail closed until factory_v2 (or legacy public) prose view is present.
    return bool(_available_schemas(cursor, "storyboard_prose_messages"))


def usage_view_ready(cursor):
    # Fail closed until factory_v2 (or legacy public) usage view is present.
    return bool(_available_schemas(cursor, "storyboard_run_usage"))


def run_usage(cursor, project, issue_id, *, owner=None):
    # HOME non-withheld issues only. Unmeasured token counts stay NULL.
    if not _is_allowed_project(project):
        return []
    schema = _target_schema(
        cursor, "storyboard_run_usage", project, issue_id, owner=owner
    )
    if schema is None:
        return []
    relation = f"{schema}.storyboard_run_usage"
    embargo = _embargo_sql(cursor, relation)
    cursor.execute(
        f"""SELECT run_id, origin, model, arm, input_tokens, cached_input_tokens,
                  output_tokens, created_at, closed_at
           FROM {relation}
           WHERE itsaplan_project = %s AND issue_id = %s{embargo}
           ORDER BY created_at, run_id""",
        (project, issue_id),
    )
    return [row for row in cursor.fetchall() if not _is_embargoed_row(row)]
