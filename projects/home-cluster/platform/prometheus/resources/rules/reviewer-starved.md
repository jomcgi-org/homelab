# Reviewer starved heads

| Alert | Fires when |
| --- | --- |
| `FactoryReviewStarved` | A binding has a head with green required checks and no running review, more than 2 hours after its push or ready time, for 15 minutes (warning). |

The reviewer heals this case itself. A head that has waited 45 minutes
(`StarveAfter`) starts before fresher heads, oldest wait first, whatever the
issue priority (HOME-1728). So a wait that passes 2 hours means the healer
cannot act.

The reviewer counts starved heads on its full passes, which run about once
an hour in webhook mode, and not at startup. Between full passes it only
drops a head whose review starts or whose PR moves. So after a restart the
gauges can be absent for up to an hour, and a new starved head can show up
to an hour late.

1. Read `factory_reviewer_reviews_in_flight` and
   `factory_reviewer_starved_heads`. All slots busy and many starved heads
   mean the reviewer cannot keep up. Look for long or stuck reviews
   (`factory_reviewer_sessions_deleted_total{reason="stuck"}`) and model
   quota holds in the reviewer logs.
2. If slots are free, read the reviewer logs for the waiting PR. A failed
   GitHub call (`create_check`, `statuses`) or a quota hold stops its start.
3. The wait counts from the head's push or ready time, so it includes CI
   time. A slow CI run can make the alert fire soon after CI turns green.
   A rebase or an empty commit starts a new wait, so do not push to make a
   review start.
