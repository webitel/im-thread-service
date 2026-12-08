-- +goose Up
-- +goose StatementBegin
-- thread is a busy table: do not queue behind a long transaction and block
-- every reader and writer meanwhile; fail fast and let the migration be re-run.
set local lock_timeout = '3s';

-- The thread's current open conversation, kept by the conversation store.
-- First, so the migration queues for one ACCESS EXCLUSIVE lock on thread and
-- does not hold the foreign key's lock on it while waiting.
-- Nullable without a default: a catalog-only change, existing rows are not
-- rewritten. ALTER TABLE takes the ACCESS EXCLUSIVE lock even when IF NOT
-- EXISTS makes it a no-op, so skip it where the column is already there.
do $$
begin
    if not exists (
        select 1
        from pg_catalog.pg_attribute
        where attrelid = 'im_thread.thread'::regclass
          and attname = 'conversation_id'
          and not attisdropped
    ) then
        alter table "im_thread"."thread"
            add column if not exists "conversation_id" uuid;
    end if;
end
$$;

-- One customer session inside a permanent thread. A thread holds at most one
-- open conversation; first_message_id is the boundary used when a conversation
-- has to be split and its later messages moved to a new one. flow_ended_at
-- marks that the owner flow no longer runs and the conversation waits for its
-- agents to leave.
create table if not exists "im_thread"."conversation" (
    "id"               uuid        not null default uuidv7(),
    "domain_id"        bigint      not null,
    "thread_id"        uuid        not null,
    "created_at"       timestamptz not null default now(),
    "closed_at"        timestamptz,
    "close_reason"     text,
    "first_message_id" uuid        not null,
    "flow_ended_at"    timestamptz,
    constraint "pk_conversation" primary key ("id"),
    constraint "fk_conversation_thread" foreign key ("thread_id")
        references "im_thread"."thread" ("id") on delete cascade,
    constraint "chk_conversation_close_reason" check (
        "close_reason" in ('flow_end', 'flow_err', 'client_leave', 'agent_leave', 'flow_lost')
    ),
    constraint "chk_conversation_closed" check (("closed_at" is null) = ("close_reason" is null))
);

create unique index if not exists "uq_conversation_thread_open"
    on "im_thread"."conversation" ("thread_id")
    where "closed_at" is null;

create index if not exists "idx_conversation_thread_created"
    on "im_thread"."conversation" ("thread_id", "created_at" desc);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Destructive: drops every conversation and the thread link to it.
set local lock_timeout = '3s';

alter table "im_thread"."thread"
    drop column if exists "conversation_id";
drop table if exists "im_thread"."conversation";
-- +goose StatementEnd
