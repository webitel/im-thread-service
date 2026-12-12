-- +goose Up
-- +goose StatementBegin
set local lock_timeout = '3s';

alter table "im_thread"."thread_variables"
    drop constraint if exists "thread_variables_pkey";

alter table "im_thread"."thread_variables"
    add constraint "uq_thread_variables_thread_conversation"
        unique nulls not distinct ("thread_id", "conversation_id");

alter table "im_thread"."thread_variables"
    add constraint "fk_thread_variables_conversation" foreign key ("conversation_id")
        references "im_thread"."conversation" ("id") on delete cascade;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
set local lock_timeout = '3s';

delete from "im_thread"."thread_variables" where "conversation_id" is not null;

alter table "im_thread"."thread_variables"
    drop constraint if exists "fk_thread_variables_conversation";

alter table "im_thread"."thread_variables"
    drop constraint if exists "uq_thread_variables_thread_conversation";

alter table "im_thread"."thread_variables"
    add constraint "thread_variables_pkey" primary key ("thread_id");
-- +goose StatementEnd
