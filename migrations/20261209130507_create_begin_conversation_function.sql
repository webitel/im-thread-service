-- +goose Up
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION im_thread.begin_conversation(
  p_thread_id uuid,
  p_domain_id bigint,
  p_member_id uuid,
  p_start_message_id uuid
)
 RETURNS SETOF im_thread.conversation
 LANGUAGE plpgsql
AS $function$
declare
  v_is_owner   boolean;
  v_cur        uuid;
  v_start_conv uuid;
  v_prev_id    uuid;
  v_found      boolean := false;
  v_new        im_thread.conversation;
begin
  perform pg_advisory_xact_lock(hashtextextended('begin_conversation:' || p_thread_id, 0));

  select coalesce(t.owner_bot_id = p_member_id, false)
    into v_is_owner
  from im_thread.thread as t
  where t.id = p_thread_id and t.domain_id = p_domain_id;

  if not found then
    return;
  end if;

  select c.id
    into v_cur
  from im_thread.conversation as c
  where c.thread_id = p_thread_id
    and c.domain_id = p_domain_id
    and c.closed_at is null
  order by c.created_at desc, c.id desc
  limit 1;

  if not v_is_owner then
    return query
      select c.* from im_thread.conversation as c where c.id = v_cur;
    return;
  end if;

  if p_start_message_id is not null then
    select m.conversation_id,
           (select pm.id
              from im_message.messages as pm
             where pm.thread_id = m.thread_id
               and pm.conversation_id = m.conversation_id
               and pm.id < m.id
             order by pm.id desc
             limit 1)
      into v_start_conv, v_prev_id
    from im_message.messages as m
    join im_thread.thread_dialog as td on td.id = m.member_id
    where m.id = p_start_message_id
      and m.thread_id = p_thread_id
      and m.domain_id = p_domain_id
      and td.is_bot is false;

    v_found := found;
  end if;

  if not v_found then
    if v_cur is not null then
      return query
        select c.* from im_thread.conversation as c where c.id = v_cur;
      return;
    end if;

    insert into im_thread.conversation (thread_id, domain_id, created_at)
    values (p_thread_id, p_domain_id, now())
    returning * into v_new;

    return next v_new;
    return;
  end if;

  if v_prev_id is null then
    return query
      select c.* from im_thread.conversation as c where c.id = v_start_conv;
    return;
  end if;

  if exists (
       select 1
         from im_thread.conversation as c
        where c.thread_id = p_thread_id
          and c.domain_id = p_domain_id
          and (c.created_at, c.id) > (
                select c0.created_at, c0.id
                  from im_thread.conversation as c0
                 where c0.id = v_start_conv)
     ) then
    return query
      select c.* from im_thread.conversation as c where c.id = v_cur;
    return;
  end if;

  update im_thread.conversation
     set closed_at    = coalesce(closed_at, now()),
         close_reason = coalesce(close_reason, 'flow_end')
   where id = v_start_conv;

  insert into im_thread.conversation (thread_id, domain_id, created_at)
  values (p_thread_id, p_domain_id, now())
  returning * into v_new;

  update im_message.messages as m
     set conversation_id = v_new.id
   where m.thread_id = p_thread_id
     and m.conversation_id = v_start_conv
     and m.id >= p_start_message_id;

  return next v_new;
  return;
end;
$function$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
drop function if exists "im_thread"."begin_conversation" (uuid, bigint, uuid, uuid);
-- +goose StatementEnd
