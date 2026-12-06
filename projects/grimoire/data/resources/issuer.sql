-- Move the restored Grimoire accounts from the hub Authentik to the factory
-- Authentik (HOME-1841, Joe's decision of 2026-12-06).
--
-- The hub issued the identities of the restored app_user rows. The factory
-- Authentik cannot reproduce the hub's subjects, so its grimoire provider
-- sends the account's email as the subject (sub_mode user_email,
-- projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/).
-- This rewrites each hub identity to that pair: the factory issuer and the
-- row's own email. The email is already unique and in lower case
-- (app_user_email_key, app_user_email_normalized_chk), as is the subject the
-- provider sends, so the pair stays unique and matches.
--
-- A row whose email is a legacy "@username" login label holds no mailbox,
-- so no factory account could match it: it keeps its hub identity, and the
-- log counts it.
--
-- Idempotent: it changes only rows that still carry the hub issuer. Rows
-- with no identity, a Cloudflare Access identity or a factory identity do
-- not change.
UPDATE grimoire.app_user
SET issuer = 'https://factory-auth.jomcgi.dev/application/o/grimoire/',
    subject = email
WHERE issuer = 'https://auth.jomcgi.dev/application/o/grimoire/'
  AND email NOT LIKE '@%';

-- The issuers and their row counts, for the Job log. No email or subject.
SELECT coalesce(issuer, '(none)') AS issuer, count(*) AS accounts
FROM grimoire.app_user
GROUP BY 1
ORDER BY 1;

-- Hub identities left as they were: the legacy "@username" rows.
SELECT count(*) AS hub_label_rows_skipped
FROM grimoire.app_user
WHERE issuer = 'https://auth.jomcgi.dev/application/o/grimoire/'
  AND email LIKE '@%';
