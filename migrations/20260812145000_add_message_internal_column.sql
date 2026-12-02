-- +goose Up
-- +goose StatementBegin
-- v_messages selects m.internal from 20260812150000 onwards, but no migration on
-- main ever added the column, so migrating a new database stopped there with
-- "column m.internal does not exist". Versioned just before the first view that
-- reads it; databases that already have the column apply it out of order.
--
-- messages is a busy table and ALTER TABLE takes its ACCESS EXCLUSIVE lock even
-- when IF NOT EXISTS turns it into a no-op: skip the ALTER where the column is
-- already there, and elsewhere fail fast instead of queueing every reader and
-- writer behind a long transaction (re-run the migration). Constant default ->
-- metadata-only, no table rewrite.
set local lock_timeout = '3s';

do $$
begin
    if not exists (
        select 1
        from pg_catalog.pg_attribute
        where attrelid = 'im_message.messages'::regclass
          and attname = 'internal'
          and not attisdropped
    ) then
        alter table "im_message"."messages"
            add column if not exists "internal" boolean not null default false;
    end if;
end
$$;
-- +goose StatementEnd

-- +goose Down
-- Intentionally empty: v_messages depends on the column, and on databases that
-- had it before this migration it is not ours to drop.
