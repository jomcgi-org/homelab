Includes: projects/home-cluster/platform/REVIEW.md

# Review: Home Manager

- `/api/` fails closed: a request without exactly one `X-Home-User` value gets 401, and a change from another origin gets 403. Only the edge Gateway may reach port 8080, because the server trusts `X-Home-*`.
- PostgreSQL keeps only the SHA-256 hash of a calendar token. The secret appears once, in the answer that makes it, and never in a log, an error or the activity list. `/cal/` stays read-only and gives every bad or revoked token the same 404.
- The pod holds no model provider key and has no internet egress. Model calls go only to `roam-broker:8082`, and a chat tool changes only tasks and areas, each change with an activity entry that undo can reverse.
