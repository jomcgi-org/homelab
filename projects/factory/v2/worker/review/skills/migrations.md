---
name: SQL migrations
description: Check compatibility during a rolling deployment.
paths:
  - "**/migrations/*.sql"
---

Check the migration against existing rows. Can the old and new versions both
read and write the schema during rollout and after a rollback?
