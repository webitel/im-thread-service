-- +goose NO TRANSACTION

-- +goose Up

-- Serves the "last content message" lateral of thread search: latest non-system (type <> 4) message of a thread.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_messages_thread_last_content
    ON im_message.messages (thread_id, id DESC)
    WHERE deleted_at IS NULL AND type <> 4;

-- +goose Down

DROP INDEX CONCURRENTLY IF EXISTS im_message.idx_messages_thread_last_content;
