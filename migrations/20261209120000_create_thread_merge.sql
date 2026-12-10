-- +goose Up
-- +goose StatementBegin
-- thread and conversation are busy tables: fail fast instead of queueing
-- behind a long transaction and blocking every reader meanwhile.
set local lock_timeout = '3s';

-- A direct thread absorbed into another one by a contact merge
-- (ThreadManagement.MergeContactThreads): the absorbed thread is closed and its
-- history is shown in the survivor. absorbed_thread_id is the key, so a thread
-- is absorbed at most once; chains (A absorbed into B, B into C) are followed
-- recursively by the history reads.
create table if not exists "im_thread"."thread_merge" (
    "absorbed_thread_id" uuid        not null,
    "survivor_thread_id" uuid        not null,
    "domain_id"          bigint      not null,
    "source_contact_id"  uuid        not null,
    "target_contact_id"  uuid        not null,
    "merged_at"          timestamptz not null default now(),
    constraint "pk_thread_merge" primary key ("absorbed_thread_id"),
    constraint "fk_thread_merge_absorbed" foreign key ("absorbed_thread_id")
        references "im_thread"."thread" ("id") on delete cascade,
    constraint "fk_thread_merge_survivor" foreign key ("survivor_thread_id")
        references "im_thread"."thread" ("id") on delete cascade,
    constraint "chk_thread_merge_distinct" check ("absorbed_thread_id" <> "survivor_thread_id")
);

create index if not exists "idx_thread_merge_survivor"
    on "im_thread"."thread_merge" ("survivor_thread_id");

-- A conversation of an absorbed thread is closed with reason thread_merged.
alter table "im_thread"."conversation"
    drop constraint if exists "chk_conversation_close_reason";
alter table "im_thread"."conversation"
    add constraint "chk_conversation_close_reason" check (
        "close_reason" in ('flow_end', 'flow_err', 'client_leave', 'agent_leave', 'flow_lost', 'thread_merged')
    );
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
set local lock_timeout = '3s';

-- The old check does not know thread_merged: an absorbed thread's bot was
-- stopped like /close, so client_leave is the closest reason it allows.
update "im_thread"."conversation"
    set "close_reason" = 'client_leave'
    where "close_reason" = 'thread_merged';

alter table "im_thread"."conversation"
    drop constraint if exists "chk_conversation_close_reason";
alter table "im_thread"."conversation"
    add constraint "chk_conversation_close_reason" check (
        "close_reason" in ('flow_end', 'flow_err', 'client_leave', 'agent_leave', 'flow_lost')
    );

drop table if exists "im_thread"."thread_merge";
-- +goose StatementEnd
