-- +goose Up
-- +goose StatementBegin
-- The conversation a variables row belongs to; null keeps the row thread-scoped.
-- The key change for conversation-scoped variables is a separate migration.
--
-- Its own migration so that only one busy table is locked at a time. Nullable
-- without a default: a catalog-only change, existing rows are not rewritten.
-- ALTER TABLE takes the ACCESS EXCLUSIVE lock even when IF NOT EXISTS makes it
-- a no-op, so skip it where the column is already there, and elsewhere fail
-- fast instead of queueing every reader and writer behind a long transaction
-- (re-run the migration).
set local lock_timeout = '3s';

do $$
begin
    if not exists (
        select 1
        from pg_catalog.pg_attribute
        where attrelid = 'im_thread.thread_variables'::regclass
          and attname = 'conversation_id'
          and not attisdropped
    ) then
        alter table "im_thread"."thread_variables"
            add column if not exists "conversation_id" uuid;
    end if;
end
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Destructive: drops the conversation of every variables row.
set local lock_timeout = '3s';

alter table "im_thread"."thread_variables"
    drop column if exists "conversation_id";
-- +goose StatementEnd
