-- The household state. Each statement is safe to run again.
create schema if not exists home;

create table if not exists home.areas (
    id uuid primary key default gen_random_uuid(),
    name text not null unique,
    sort_order int not null default 0,
    created_at timestamptz not null default now()
);

create table if not exists home.tasks (
    id uuid primary key default gen_random_uuid(),
    title text not null,
    description text not null default '',
    area_id uuid references home.areas (id) on delete set null,
    status text not null default 'todo'
        check (status in ('inbox', 'todo', 'in_progress', 'waiting', 'done', 'archived')),
    owner text not null default 'either'
        check (owner in ('joe', 'anna', 'both', 'either')),
    execution_mode text not null default 'diy'
        check (execution_mode in ('diy', 'contractor', 'purchase', 'admin')),
    urgency smallint not null default 2 check (urgency between 1 and 4),
    impact smallint not null default 2 check (impact between 1 and 3),
    effort_minutes int check (effort_minutes is null or effort_minutes >= 0),
    cost_min_pence int check (cost_min_pence is null or cost_min_pence >= 0),
    cost_max_pence int check (cost_max_pence is null or cost_max_pence >= 0),
    actual_cost_pence int check (actual_cost_pence is null or actual_cost_pence >= 0),
    due_date date,
    target_date date,
    remind_at timestamptz,
    recurrence_days int check (recurrence_days is null or recurrence_days > 0),
    blocked_by_id uuid references home.tasks (id) on delete set null,
    -- The next occurrence that the completion of this task added.
    spawned_task_id uuid references home.tasks (id) on delete set null,
    completed_at timestamptz,
    created_by text not null,
    updated_by text not null,
    created_at timestamptz not null default now(),
    updated_at timestamptz not null default now(),
    check (cost_min_pence is null or cost_max_pence is null or cost_min_pence <= cost_max_pence)
);
create index if not exists tasks_area_id on home.tasks (area_id);
create index if not exists tasks_blocked_by_id on home.tasks (blocked_by_id);
create index if not exists tasks_spawned_task_id on home.tasks (spawned_task_id);

create table if not exists home.activity_log (
    id uuid primary key default gen_random_uuid(),
    batch_id uuid,
    actor_sub text not null,
    actor_name text not null,
    action text not null,
    entity_type text not null,
    entity_id uuid,
    summary text not null,
    before_json jsonb,
    after_json jsonb,
    undone_at timestamptz,
    created_at timestamptz not null default now()
);
create index if not exists activity_log_created_at on home.activity_log (created_at desc);
create index if not exists activity_log_batch_id on home.activity_log (batch_id);

create table if not exists home.chat_messages (
    id uuid primary key default gen_random_uuid(),
    thread_id uuid not null,
    role text not null check (role in ('user', 'assistant')),
    author_sub text not null,
    author_name text not null,
    content text not null,
    tool_calls_json jsonb not null default '[]'::jsonb,
    batch_id uuid,
    model text not null default '',
    created_at timestamptz not null default now()
);
create index if not exists chat_messages_thread on home.chat_messages (thread_id, created_at);

create table if not exists home.calendar_tokens (
    id uuid primary key default gen_random_uuid(),
    label text not null,
    token_hash text not null unique,
    created_by text not null,
    created_at timestamptz not null default now(),
    revoked_at timestamptz
);

-- Two keys: areas_seeded (the starter areas ran once) and chat_thread_id (the
-- current chat thread).
create table if not exists home.settings (
    key text primary key,
    value text not null
);

-- The starter areas go in once. A household that deletes them all keeps none.
insert into home.areas (name, sort_order)
select starter.name, starter.sort_order
from (
    values
    ('Kitchen', 1),
    ('Bathroom', 2),
    ('Living Room', 3),
    ('Bedroom', 4),
    ('Hallway & Storage', 5),
    ('Garden & Exterior', 6),
    ('Admin & Paperwork', 7),
    ('Maintenance', 8)
) as starter (name, sort_order)
where not exists (select 1 from home.areas)
    and not exists (select 1 from home.settings where key = 'areas_seeded');
insert into home.settings (key, value) values ('areas_seeded', 'true')
on conflict (key) do nothing;
