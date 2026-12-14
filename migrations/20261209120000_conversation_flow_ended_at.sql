-- +goose Up
-- +goose StatementBegin
set local lock_timeout = '3s';

-- Nullable without a default: existing rows are not rewritten.
alter table "im_thread"."conversation"
    add column if not exists "flow_ended_at" timestamptz;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
set local lock_timeout = '3s';

alter table "im_thread"."conversation"
    drop column if exists "flow_ended_at";
-- +goose StatementEnd
