"""Read connector facts for an already filtered itsaplan issue in one transaction."""


def revert_column_ready(cursor):
    cursor.execute("""SELECT EXISTS (
        SELECT 1 FROM pg_catalog.pg_attribute
        WHERE attrelid = to_regclass('public.storyboard_delivery')
          AND attname = 'reverted_at' AND NOT attisdropped
    ) AS ready""")
    return cursor.fetchone()["ready"]


def delivery(cursor, project, issue_id, revert_ready):
    extra = ", reverted_at" if revert_ready else ""
    cursor.execute(
        f"""SELECT issue_key, state, review_rounds, pr_number, merged_at{extra}
           FROM public.storyboard_delivery
           WHERE itsaplan_project = %s AND issue_id = %s""",
        (project, issue_id),
    )
    return cursor.fetchone()


def session_messages(cursor, project, issue_id):
    # The view returns HOME only, and only completed tasks that the binding's
    # own agent ran: never the security agent's sessions.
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
    cursor.execute(
        """SELECT pr_number, head_sha, conclusion, title, summary, completed_at,
                  review_round
           FROM public.storyboard_reviews
           WHERE itsaplan_project = %s AND issue_id = %s
           ORDER BY completed_at, head_sha""",
        (project, issue_id),
    )
    return cursor.fetchall()


def reviews_view_ready(cursor):
    # The views arrive with connector migrations HOME-1038 and HOME-1074,
    # which adds review_round. Until then the timeline has no PR or review
    # events.
    cursor.execute(
        """SELECT to_regclass('public.storyboard_pull_requests') IS NOT NULL
                  AND EXISTS (
                      SELECT 1 FROM pg_catalog.pg_attribute
                      WHERE attrelid = to_regclass('public.storyboard_reviews')
                        AND attname = 'review_round' AND NOT attisdropped
                  ) AS ready"""
    )
    return cursor.fetchone()["ready"]


def messages_view_ready(cursor):
    # The view is absent until the connector applies its migration. The
    # factory and storyboard charts roll out independently.
    cursor.execute(
        """SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_attribute
             WHERE attrelid = to_regclass('public.storyboard_prose_messages')
               AND attname = 'secret_read_filtered' AND NOT attisdropped) AS ready"""
    )
    return cursor.fetchone()["ready"]


def usage_view_ready(cursor):
    # The view is absent until the connector applies its migration. The
    # factory and storyboard charts roll out independently.
    cursor.execute(
        "SELECT to_regclass('public.storyboard_run_usage') IS NOT NULL AS ready"
    )
    return cursor.fetchone()["ready"]


def run_usage(cursor, project, issue_id):
    # HOME non-withheld issues only. Unmeasured token counts stay NULL.
    cursor.execute(
        """SELECT run_id, origin, model, arm, input_tokens, cached_input_tokens,
                  output_tokens, created_at, closed_at
           FROM public.storyboard_run_usage
           WHERE itsaplan_project = %s AND issue_id = %s
           ORDER BY created_at, run_id""",
        (project, issue_id),
    )
    return cursor.fetchall()
