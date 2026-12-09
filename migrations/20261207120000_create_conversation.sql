-- +goose Up
-- +goose StatementBegin
-- messages and thread_variables are busy tables: fail fast instead of queueing
-- behind a long transaction and blocking every reader meanwhile.
set local lock_timeout = '3s';

create table if not exists "im_thread"."conversation" (
    "id"           uuid        not null default uuidv7(),
    "domain_id"    bigint      not null,
    "thread_id"    uuid        not null,
    "created_at"   timestamptz not null default now(),
    "closed_at"    timestamptz,
    "close_reason" text,
    constraint "pk_conversation" primary key ("id"),
    constraint "fk_conversation_thread" foreign key ("thread_id")
        references "im_thread"."thread" ("id") on delete cascade,
    constraint "chk_conversation_close_reason" check (
        "close_reason" in ('flow_end', 'flow_err', 'client_leave', 'agent_leave', 'flow_lost')
    ),
    constraint "chk_conversation_closed" check (("closed_at" is null) = ("close_reason" is null))
);

-- A thread has at most one open conversation.
create unique index if not exists "uq_conversation_thread_open"
    on "im_thread"."conversation" ("thread_id")
    where "closed_at" is null;

create index if not exists "idx_conversation_thread_created"
    on "im_thread"."conversation" ("thread_id", "created_at" desc);

-- Nullable without a default: existing rows are not rewritten.
alter table "im_message"."messages"
    add column if not exists "conversation_id" uuid;

alter table "im_thread"."thread_variables"
    add column if not exists "conversation_id" uuid;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
set local lock_timeout = '3s';

alter table "im_thread"."thread_variables"
    drop column if exists "conversation_id";
alter table "im_message"."messages"
    drop column if exists "conversation_id";
drop table if exists "im_thread"."conversation";
-- +goose StatementEnd
