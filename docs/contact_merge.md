# Contact merge: thread hand-over (`MergeContactThreads`)

`ThreadManagement.MergeContactThreads` is step 2 of the gateway's
`Account.LinkIdentity` orchestration (WMSG-497): an anonymous widget guest
(source contact) logged in on the customer site and was linked to the
authenticated customer contact (target). Contacts are not merged; the guest's
threads are handed over to the target, and the target's older direct threads
with the same bot are absorbed into them.

Service-to-service only: not exposed by the gateway's public API. The server
does no per-call authorization; like every internal RPC it trusts its network,
and client certificates are verified only when `service.conn.verify_certs`
(mTLS) is enabled. The end-user JWT payload the gateway propagates
(`x-jwt-payload`) is accepted but dropped from the context, so no event or
provider call made by the merge carries it. Idempotent and safe to retry.

Code: `internal/service/thread_merge.go`, store
`internal/store/postgres/thread_merge_store.go`, migration
`migrations/20261209140000_create_thread_merge.sql`.

## Hand-over (one transaction per source thread)

For every owner, non-bot membership of the source (`ThreadMergeStore.ListSources`):

1. Find the target's live direct threads (owner, non-bot) with the survivor's
   owner bot as an active member (`ListAbsorbable`); lock the survivor and
   them in one pass in id order (`ThreadStore.LockForUpdate`), re-read under
   the locks. If the set grew meanwhile, the transaction rolls back and re-runs
   with the grown set locked up front (3 attempts; on the last one late
   arrivals are left for a later merge), so locks are never taken out of order.
2. Source no longer an active member and target is → `already_done`
   (absorbed ids from `thread_merge`), nothing is written.
3. Target not a member yet → create its membership as a copy of the source's:
   same role / via / permissions / title, `invited_by = null` (the target is
   the thread's customer for conversations), read/delivered horizons and
   unread counter (`CopyMemberState`), the source's tags (`CopyTags`).
4. Soft-delete the source membership, `leave_reason = 'identity_linked'`;
   drop its tags (`ThreadTagHooks.OnMemberLeft`).
5. Absorb each target thread (below) — only when the survivor may absorb
   (`survivorCanAbsorb`, checked under the survivor lock, which `AddMember`
   takes too): it is a **direct** thread and its active members are only the
   source, the target, bots and operators (contacts of the `webitel` issuer,
   `ContactInfoProvider.IsOperator`, 500 ms per lookup). Any other member
   (e.g. a contact the guest invited) or an unresolved one blocks absorption:
   the survivor's merged history is readable by every member, so it would
   expose the target's older threads. The membership is still handed over;
   the target's threads stay as they are.
6. System message `identity_linked` in the survivor (below), `member.left`
   for the source, `member.joined` for the target (only when created in 3).

The survivor is the same thread: `thread_id` and the bot flow
(flow_manager session `thread_id.bot_sub`) continue. After commit: system
messages go to the providers, `ContactIdentification.IdentifyNewThread(survivor)`.

No `member_removed` / `transferred` message is written in the survivor:
call_center cancels the client session on those.

## Absorbing a target thread

1. Empty the whole bot control stack (every entry popped with `client_leave`)
   and clear the controller. Only the active controller gets
   `bot.control.released` (`client_leave`); unlike `/close`, no bot below it
   is granted control, so no flow starts in the closed thread.
2. Close the open conversation with reason `thread_merged`.
3. Copy the target's tags to the survivor; soft-delete the target's membership
   with `leave_reason = 'thread_merged'`.
4. System message `thread_merged` + `member.left` anchored to it. No
   `member_removed` is written: `thread_merged` already says why the target
   left, and a "Member removed" line authored by the target itself would only
   add noise to the merged history. call_center ends the absorbed thread's
   session on `thread_merged` (where `absorbed_thread_id` equals the thread).
5. Fold data into the survivor without overriding it (`MergeThreadData`):
   thread variables only for missing keys, `crm_contact_id`/`crm_contact_source`
   only when the survivor has no binding, union of CRM contact candidates.
6. Row in `im_thread.thread_merge`; outbox event `thread.merged.v1`.

Group threads are never absorbed and never absorb (survivor). Operators of the absorbed thread stay members.

An absorbed thread is read-only for every member left in it (bot, operator):
`ResolveThread` skips threads with a `thread_merge` row as `absorbed_thread_id`,
so a send addressed to the absorbed `thread_id` fails with `PermissionDenied`
("member isn't part of the thread"). Otherwise such a message would reach no
customer yet show up in the survivor's merged history. A send of the target
contact to the bot by peer resolves to the survivor, the only thread they are
still a member of.

## Events and system messages

| What | Where | Payload |
|---|---|---|
| `message.created`, system `identity_linked` | survivor, `im_message.<thread_id>.message.created.v1` | body `Anonymous user logged in as <target_name>`; author = target contact / its new membership; `to` = every active member, bots included. Metadata (all strings): `source_member_id`, `source_contact_id`, `source_sub`, `source_iss`, `target_member_id`, `target_contact_id`, `target_sub`, `target_iss`, `target_name`, `absorbed_thread_ids` (comma-separated), `app_id` |
| `member.left` | survivor, `im_thread.<thread_id>.member.<source_contact_id>.left.v1` | `system.type = identity_linked`, metadata as above + `leave_reason = identity_linked` |
| `member.joined` | survivor, `im_thread.<thread_id>.member.<target_contact_id>.joined.v1` | `system.type = identity_linked` |
| `bot.control.released` | absorbed | reason `client_leave`, active controller only, `next_member_id` empty; no `bot.control.granted` |
| `message.created`, system `thread_merged` | absorbed | metadata `survivor_thread_id`, `absorbed_thread_id` |
| `member.left` | absorbed | anchored to the `thread_merged` message; `system.type = thread_merged`, metadata `survivor_thread_id`, `absorbed_thread_id`, `removed_member_id`, `leave_reason = thread_merged` |
| `im.thread.thread.merged` | `im_thread.<absorbed_thread_id>.thread.merged.v1` on `im_message.events` | `survivor_thread_id`, `absorbed_thread_id`, `domain_id`, `contact_id` (target), `participants` (absorbed members before the merge), `occurred_at` (RFC 3339) |

`thread.merged.v1` is not journaled (not part of `GetUpdates`).

## History

`SearchThreadMessagesHistory` and `SearchMessages` expand the thread filter
recursively through `thread_merge` (absorbed → survivor chains; `UNION` stops
on cycles).

A message of an absorbed thread is returned with `thread_id` = the requested
thread and `origin_thread_id` = the absorbed thread it was posted in. Without a
thread filter `thread_id` is the last survivor in the chain where the caller is
an active member. When there is none (an operator of the absorbed thread who
was never added to the survivor), the message keeps its own `thread_id` and
`origin_thread_id` is empty, as for any other message. The merge target is no
longer a member of the absorbed thread, so a client must open `thread_id`,
never `origin_thread_id`.
Without a thread filter both need `thread_id` among the requested `fields`
(or no `fields` at all).

Such messages keep the `seq` of the absorbed thread, so `seq` may repeat under
one `thread_id`: skip messages with `origin_thread_id` when computing read
state by `seq`. They are read-only: reactions, edit and reply are not
supported on them.

Access: the history requires an active membership of the requested thread.
`SearchMessages` lets an active member search the same messages (the whole
thread and everything absorbed into it, also what is older than the
membership: the target of a merge joins the survivor after the guest's
messages); a closed membership covers only its own period.

## ResolveThread

`ThreadStore.ResolveThread` orders candidates deterministically (thread with
an open conversation first, then newest `updated_at`) before `limit 1`.
