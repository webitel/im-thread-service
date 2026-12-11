-- +goose Up
alter table im_message.messages
    add column if not exists internal boolean not null default false;

-- +goose Down
