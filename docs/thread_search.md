# Thread Search Endpoint Documentation

This endpoint is designed to retrieve a list of dialogues (threads) with support for filtering, pagination, sorting, and selective field loading (including the last message).

## Request (ThreadSearchRequest)

### 1. Data Selection (Fields)
*   **`fields`** (string array): Defines which fields should be returned in the response.
    *   **Note:** If the array is empty, the backend returns a default set: `id`, `domain_id`, `created_at`, `updated_at`, `kind`, `owner`, `subject`, `description`, `member_ids`.
    *   To include the last message object, you must explicitly pass `"last_msg"` in the `fields` array.
    *   To retrieve detailed member information, pass `"members"`.
    *   **`source`** (object, optional): the provider gate the thread came from: `{id, name, type}` where `id` is the gate id, `name` its display name and `type` the provider type (for example `telegram_bot`). The `id` comes from the `via` of the thread's non-bot member row; `name` and `type` are empty while the gate has no reference row yet (see eventual consistency below). Omitted only when no member has a gate.
    *   **`queue`** (object, optional): the call_center queue through which the requesting agent (`self_id`) received the thread: `{id, name}`. It is omitted when the agent's own membership has no queue, or the queue has no reference row yet (`queue` is never returned as `{id, name: ""}`).
    *   `source` and `queue` are part of the default set of **Search and SearchLeft** (not `Get`). `Get` does not include them by default, but `source` can be requested explicitly via `fields`; `queue` is resolved by `Get` only when `caller_id` is set (the caller's own queue, null when the caller is not a member, e.g. a preview owner); without `caller_id` it is always null.
    *   **SearchLeft (left threads):** the same `source` and `queue` are returned by default. Each item is one closed membership period, so `queue` is the queue through which the agent received the thread in **that** period (not the thread's current queue). `source` is thread-level, as in Search. The `source_name` and `queue_name` sort keys work too, with `NULLS LAST` in both directions.
    *   **`last_content_msg`** (object, optional, opt-in): the last **non-system** message (`type <> SYSTEM`) of the thread, in the same shape as `last_msg`. `last_msg` is unchanged and may be a system message (member added/removed); `last_content_msg` is null when the thread has only system messages. Served by `idx_messages_thread_last_content`.
    *   **`joined_at`** (timestamp, opt-in): when the requesting caller (`self_id`) joined the thread: the `created_at` of the caller's newest active `thread_dialog` row. A rejoin creates a new row, so `joined_at` moves forward; `created_at` of the thread is unchanged. Null when the caller is not an active member (for example a domain-wide `system_call` search). For an operator this is the moment the chat was accepted; for a customer it is their own join time.
    *   Neither field is in the default set, so a request without them returns exactly the same data and SQL as before.

### 2. Pagination and Limits
*   **`page`** (int32): Page number. Starts at 1.
*   **`size`** (int32): Number of records per page. Minimum 1, maximum 100.
    *   *Under the hood:* The backend requests `size + 1` records. If more than `size` records are returned, the `next` flag in the response is set to `true`.

### 3. Sorting
*   **`sort`** (string): The field to sort by, with a mandatory direction prefix.
    *   `+` (Ascending / ASC)
    *   `-` (Descending / DESC)
*   **Sortable fields:** `id`, `domain_id`, `created_at`, `updated_at`, `kind`, `owner`, `subject`, `description`, `last_msg_at`, `joined_at`.
*   **`joined_at`** is sortable (`+joined_at` / `-joined_at`, `timestamptz`), `NULLS LAST` in both directions, and keyset-compatible: the cursor carries the timestamp and `id` is the tie-breaker. It can be sorted without being requested in `fields`.
*   **`counterpart_name`** (sort-only) sorts by the name of the thread's counterpart as the caller sees it, `NULLS LAST` in both directions. The counterpart is one active member other than the caller, chosen deterministically: members with a name first, then non-bots before bots (bots rank last), then members of another issuer than the caller (the customer for an operator, the operator for a customer), then the earliest joined (`created_at`, `id`). The name is the **per-reader display name**: an external caller (contact issuer other than `webitel`) sees an operator's `chat_display_name`, falling back to the real `name`, and never the operator's username or phone; operators see `name`, then `username`, then `phone`. Threads without a counterpart sort last. Keyset cursors work (text key, `id` tie-breaker).
*   Unknown sort keys fall back to the default `-last_msg_at` (they are not ignored).
*   **Sort-only keys:** `source_name` and `queue_name` sort by the display name of the provider gate and the queue. They are accepted only in `sort`, never in `fields`, and are not returned.
*   **NULLs last:** for `source_name` and `queue_name`, threads without a name sort last in both `+` and `-` directions (`NULLS LAST`).
*   **Example:** For a standard chat list ordered from newest to oldest, use `"-last_msg_at"` or `"-updated_at"`.

*   **Eventual consistency of names:** `source` and `queue` names are kept in local reference tables and refreshed when inbound messages carry gate info (`source`) or when an agent is assigned to the thread through a queue (`queue`). Threads created before this feature may have no reference row yet, so `source` comes without a name, `queue` is omitted, and their name sort keys place them last until the next refresh.

### 4. Filtering and Search
*   **`q`** (string): Full-text search (up to 256 characters), case-insensitive partial match (`ilike`). A thread matches when the term appears in any of:
    *   the `subject` (groups/channels) or the direct `title`;
    *   the `name` or `username` of any of its active members — so a chat is findable by who is in it;
    *   any value of the thread variables — so a chat is findable by data collected with it (phone number, tax id, any custom variable).
    *   Wildcards typed by the user (`%`, `_`) are escaped and matched literally.
*   **`q_scope`** (enum): what `q` is matched against.
    *   `ALL` (default): everything listed above; the SQL is unchanged.
    *   `COUNTERPARTS`: only the other participants (everyone except the caller, bots included) by the same per-reader display name as the `counterpart_name` sort. Subject, title, thread variables and the caller's own name are not searched, and an external caller cannot find an operator by real name, username or phone.
*   **`ids`** (UUID array): Filter by specific thread IDs.
*   **`domain_ids`** (int32 array): Filter by domain (must be > 0).
*   **`kinds`** (enum array): Filter by thread type (1 - DIRECT, 2 - GROUP, 3 - CHANNEL). **0 (UNKNOWN) is prohibited.**
*   **`owners`** (UUID array): Filter by thread owner IDs.
*   **`member_ids`** (UUID array): Filter threads where the specified users are members.

---

## Response (SearchThreadResponse)

*   **`items`** (`Thread` object array): The found dialogues containing the fields requested in the `fields` parameter.
*   **`next`** (boolean): Indicates if a next page exists. Used by clients to implement infinite scrolling.

---

## Guidelines for Clients

1.  **Chat Naming (Subject):**
    Clients do not need to manually calculate names for Direct chats. If the `subject` field is requested, the backend automatically returns the `title` from Direct settings (if `kind == 1`), or the standard `subject` for groups and channels.
2.  **Retrieving the Last Message:**
    To display the last message preview in the chat list, ensure `"last_msg"` is added to `ThreadSearchRequest.fields`. The `last_msg` object includes the text, type, sender, metadata, and attachments (documents, images with thumbnails).
3.  **Traffic Optimization:**
    Avoid requesting `"members"` (full member data) in the general chat list unless necessary for the UI. Use the default field set or `"member_ids"` for lazy loading instead.
4.  **Chat List Ordering:**
    To correctly sort chats based on new activity, pass `sort: "-last_msg_at"`. This performs a JOIN with the messages table and sorts by the ID of the most recent message.
