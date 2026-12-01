-- HOME-965: the outbox item that sets an issue's Factory page field and its
-- Area label after a merge.
INSERT INTO outbox_kind (kind) VALUES ('issue_tags');
