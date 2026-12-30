-- HOME-2515. Resolve exactly one bootstrap team and one Better Auth key
-- owner column. With ON_ERROR_STOP, \gset fails on zero or multiple rows.
select t.id as team_id
from public.team t join public.project p on p.team_id = t.id
where t.slug = :'team_slug' and p.key = :'project_key'
\gset

select attname as owner_column
from pg_attribute
where attrelid = 'public.apikey'::regclass and not attisdropped
  and attname in ('user_id', 'reference_id', 'userId', 'referenceId')
\gset

-- Match agent users in this team only. Keep their accounts, delegation,
-- schedules and run history. A new installation has only the delegate.
create temporary view retired_agents as
select username, user_id from public.ai_agent
where team_id = :'team_id' and kind = 'external'
  and (lower(username) in ('factory-tla', 'homelab-codex', 'homelab-planner', 'task-agent')
       or (:'retire_reader'::boolean and lower(username) = 'homelab-codex-reader'));

update public.apikey k
set enabled = false
from retired_agents a
where k.:"owner_column" = a.user_id and k.enabled is distinct from false;

-- Report the result on every sync without exposing a key.
select a.username, count(k.:"owner_column") as active_keys
from retired_agents a
left join public.apikey k
  on k.:"owner_column" = a.user_id and k.enabled is distinct from false
group by a.username order by a.username;
