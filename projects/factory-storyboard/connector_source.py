"""Read the story from the v1 views of factory_connector in one transaction.

This is the database source of the story. A second database needs its own
connection (ARCHITECTURE.md). Each read of a row takes one issue that the board
already allows.
"""

ALLOWED_PROJECTS = frozenset({"HOME"})
USAGE_VIEW = "storyboard_run_usage"
# Every column that a read selects, filters or sorts by.
VIEWS = {
    "storyboard_delivery": (
        "itsaplan_project, issue_id, issue_key, state, review_rounds, pr_number, "
        "merged_at, reverted_at"
    ),
    "storyboard_prose_messages": (
        "itsaplan_project, issue_id, session_id, task_id, finished_at, "
        "journal_attempt, first_event, text"
    ),
    "storyboard_pull_requests": (
        "itsaplan_project, issue_id, pr_number, title, opened_at"
    ),
    "storyboard_reviews": (
        "itsaplan_project, issue_id, pr_number, head_sha, conclusion, title, "
        "summary, completed_at, review_round"
    ),
    USAGE_VIEW: (
        "itsaplan_project, issue_id, run_id, origin, model, arm, input_tokens, "
        "cached_input_tokens, output_tokens, created_at, closed_at"
    ),
}


def check_views(cursor, usage_stats):
    """Raise the database error of the first view or column that is missing.

    The query reads no row. Only the token metrics need the usage view.
    """
    for view, columns in VIEWS.items():
        if view != USAGE_VIEW or usage_stats:
            cursor.execute(f"SELECT {columns} FROM public.{view} LIMIT 0")


def has_delivery(cursor, project):
    """Whether the delivery view has a row of the project. It reads no column."""
    if project not in ALLOWED_PROJECTS:
        return False
    cursor.execute(
        """SELECT 1 FROM public.storyboard_delivery
           WHERE itsaplan_project = %s
             AND SUBSTR(UPPER(COALESCE(issue_key, '')), 1, 5) = 'HOME-'
           LIMIT 1""",
        (project,),
    )
    return cursor.fetchone() is not None


def delivery(cursor, project, issue_id):
    if project not in ALLOWED_PROJECTS:
        return None
    cursor.execute(
        """SELECT issue_key, state, review_rounds, pr_number, merged_at, reverted_at
           FROM public.storyboard_delivery
           WHERE itsaplan_project = %s AND issue_id = %s
             AND SUBSTR(UPPER(COALESCE(issue_key, '')), 1, 5) = 'HOME-'""",
        (project, issue_id),
    )
    return cursor.fetchone()


def session_messages(cursor, project, issue_id):
    # The view returns HOME only, and only completed tasks that the binding's
    # own agent ran: never the security agent's sessions.
    if project not in ALLOWED_PROJECTS:
        return []
    cursor.execute(
        """SELECT session_id, task_id, finished_at, text
           FROM public.storyboard_prose_messages
           WHERE itsaplan_project = %s AND issue_id = %s
           ORDER BY session_id, finished_at, task_id, journal_attempt, first_event""",
        (project, issue_id),
    )
    return cursor.fetchall()


def pull_requests(cursor, project, issue_id):
    # HOME only. opened_at is NULL after a re-cut (HOME-756).
    if project not in ALLOWED_PROJECTS:
        return []
    cursor.execute(
        """SELECT pr_number, title, opened_at
           FROM public.storyboard_pull_requests
           WHERE itsaplan_project = %s AND issue_id = %s""",
        (project, issue_id),
    )
    return cursor.fetchall()


def reviews(cursor, project, issue_id):
    # HOME only: the trusted reviewer check's verdict on each PR head, with
    # the connector's review round when it completed (HOME-1074).
    if project not in ALLOWED_PROJECTS:
        return []
    cursor.execute(
        """SELECT pr_number, head_sha, conclusion, title, summary, completed_at,
                  review_round
           FROM public.storyboard_reviews
           WHERE itsaplan_project = %s AND issue_id = %s
           ORDER BY completed_at, head_sha""",
        (project, issue_id),
    )
    return cursor.fetchall()


def run_usage(cursor, project, issue_id):
    # HOME non-withheld issues only. Unmeasured token counts stay NULL.
    if project not in ALLOWED_PROJECTS:
        return []
    cursor.execute(
        """SELECT run_id, origin, model, arm, input_tokens, cached_input_tokens,
                  output_tokens, created_at, closed_at
           FROM public.storyboard_run_usage
           WHERE itsaplan_project = %s AND issue_id = %s
           ORDER BY created_at, run_id""",
        (project, issue_id),
    )
    return cursor.fetchall()
