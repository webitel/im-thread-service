//go:build integration

package postgres

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
)

// Every message write stores the conversation it is given, and every read
// that feeds an event (edit, delete, retry, reaction) returns it. The
// conversation ids are synthetic: messages.conversation_id has no foreign key.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run MessageConversation ./internal/store/postgres/ -count=1 -v

func storedConversationID(t *testing.T, tx pgx.Tx, messageID uuid.UUID) *uuid.UUID {
	t.Helper()

	var id *uuid.UUID
	require.NoError(t, tx.QueryRow(t.Context(),
		`select conversation_id from im_message.messages where id = $1`, messageID).Scan(&id))

	return id
}

func TestMessageConversation_SavePaths_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	s := NewMessageStore(tx)
	author := uuid.New()
	th := newITThread(t, tx, author)

	newMsg := func(typ model.MessageType, conv *uuid.UUID) *model.Message {
		return &model.Message{
			ThreadID:       th.id,
			DomainID:       itDomainID,
			From:           shared.Peer{ID: author, Type: shared.PeerContact},
			Member:         &model.ThreadDialog{BaseModel: shared.BaseModel{ID: th.member[author]}},
			Type:           typ,
			Body:           "synthetic",
			Metadata:       map[string]any{},
			ConversationID: conv,
		}
	}

	paths := map[string]func(conv *uuid.UUID) (*model.Message, error){
		"text": func(conv *uuid.UUID) (*model.Message, error) {
			return s.SaveMessage(ctx, newMsg(model.MessageTypeText, conv))
		},
		"location": func(conv *uuid.UUID) (*model.Message, error) {
			msg := newMsg(model.MessageTypeLocation, conv)
			msg.Location = &model.MessageLocation{Latitude: 50.45, Longitude: 30.52, Address: ptrTo("synthetic")}

			return s.SaveMessageLocation(ctx, msg)
		},
		"contact": func(conv *uuid.UUID) (*model.Message, error) {
			msg := newMsg(model.MessageTypeContact, conv)
			msg.Contact = &model.MessageContact{Name: ptrTo("synthetic"), PhoneNumber: ptrTo("+380000000000")}

			return s.SaveMessageContact(ctx, msg)
		},
		"system": func(conv *uuid.UUID) (*model.Message, error) {
			msg := newMsg(model.MessageTypeSystem, conv)
			msg.System = &model.MessageSystem{Type: "user_joined", Metadata: map[string]any{}}

			return s.SaveSystemMessage(ctx, msg)
		},
		"interactive": func(conv *uuid.UUID) (*model.Message, error) {
			msg := newMsg(model.MessageTypeInteractive, conv)
			msg.Interactive = &model.MessageInteractive{}

			return s.SaveInteractiveMessage(ctx, msg)
		},
	}

	for name, save := range paths {
		t.Run(name, func(t *testing.T) {
			conv := uuid.New()

			saved, err := save(&conv)
			require.NoError(t, err)
			require.NotNil(t, saved.ConversationID, "the saved message returns its conversation")
			assert.Equal(t, conv, *saved.ConversationID)
			assert.Equal(t, &conv, storedConversationID(t, tx, saved.ID))

			saved, err = save(nil)
			require.NoError(t, err)
			assert.Nil(t, saved.ConversationID)
			assert.Nil(t, storedConversationID(t, tx, saved.ID), "no conversation is stored as null")
		})
	}
}

func TestMessageConversation_EventReads_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	s := NewMessageStore(tx)
	author, recipient := uuid.New(), uuid.New()
	th := newITThread(t, tx, author, recipient)
	conv := uuid.New()

	inConversation := func(t *testing.T) uuid.UUID {
		t.Helper()

		id, _ := th.message(t, model.MessageTypeText, author, nil)
		_, err := tx.Exec(ctx, `update im_message.messages set conversation_id = $1 where id = $2`, conv, id)
		require.NoError(t, err)

		return id
	}

	edited, err := s.EditMessage(ctx, &model.Message{
		ID:   inConversation(t),
		From: shared.Peer{ID: author, Type: shared.PeerContact},
		Body: "synthetic edit",
	})
	require.NoError(t, err)
	assert.Equal(t, &conv, edited.ConversationID, "edit returns the conversation for its event")

	deleted, err := s.DeleteMessages(ctx, []uuid.UUID{inConversation(t)}, author)
	require.NoError(t, err)
	require.Len(t, deleted.Deleted, 1)
	assert.Equal(t, &conv, deleted.Deleted[0].ConversationID, "delete returns the conversation for its event")

	original := inConversation(t)
	th.fail(t, original, th.member[recipient], model.DeliveryErrorSendFailed)

	target, err := s.GetRetryTarget(ctx, original, itDomainID)
	require.NoError(t, err)
	assert.Equal(t, &conv, target.ConversationID, "a retry learns its original's conversation")

	replacement, _ := th.message(t, model.MessageTypeText, author, nil)
	replaced, err := s.ReplaceFailedMessage(ctx, original, replacement, th.id, author)
	require.NoError(t, err)
	assert.Equal(t, &conv, replaced.ConversationID, "the replaced original keeps its conversation for its event")

	reaction, err := NewMessageReactionStore(tx).SetReaction(ctx, &model.Reaction{
		MessageID: inConversation(t),
		DomainID:  itDomainID,
		ReactorID: recipient,
		Emoji:     "👍",
	})
	require.NoError(t, err)
	assert.Equal(t, &conv, reaction.ConversationID, "a reaction learns the message's conversation")
}

func TestConversationStore_LockThread_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	s := NewConversationStore(tx)
	customer, bot, agent, stranger := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	th := newITThread(t, tx, customer, bot, agent)

	exec := func(sql string, args ...any) {
		t.Helper()

		_, err := tx.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}

	lock := func(sender uuid.UUID) *model.ConversationThread {
		t.Helper()

		state, err := s.LockThread(ctx, th.id, int(itDomainID), sender)
		require.NoError(t, err)

		return state
	}

	// The customer (no provider gate, like an application client) and the bot
	// founded the thread; the agent was added by the bot.
	exec(`update im_thread.thread_dialog set thread_role = $1 where id in ($2, $3)`, int(model.RoleOwner), th.member[customer], th.member[bot])
	exec(`update im_thread.thread_dialog set is_bot = true where id = $1`, th.member[bot])
	exec(`update im_thread.thread_dialog set thread_role = $1, invited_by = $2 where id = $3`, int(model.RoleMember), th.member[bot], th.member[agent])

	state := lock(customer)
	assert.False(t, state.HasConversations(), "no owner bot yet")
	assert.Nil(t, state.OwnerBotRole)
	assert.True(t, state.SenderIsCustomer())

	exec(`update im_thread.thread set owner_bot_id = $1 where id = $2`, th.member[bot], th.id)

	conv, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.NoError(t, err)

	state = lock(customer)
	assert.True(t, state.HasConversations(), "the owner bot founded the thread")
	assert.Equal(t, &conv.ID, state.ConversationID, "the open conversation is read after the lock")
	assert.Equal(t, int(itDomainID), state.DomainID)

	state = lock(bot)
	assert.True(t, state.SenderIsBot)
	assert.False(t, state.SenderIsCustomer(), "a founder that is a bot is not the customer")

	state = lock(agent)
	assert.False(t, state.SenderIsCustomer())
	require.NotNil(t, state.SenderRole)
	assert.Equal(t, model.RoleMember, *state.SenderRole)
	assert.Equal(t, ptrTo(th.member[bot]), state.SenderInvitedBy)

	state = lock(stranger)
	assert.Nil(t, state.SenderRole, "a non-member has no membership")
	assert.False(t, state.SenderIsCustomer())

	exec(`update im_thread.thread_dialog set deleted_at = now() where id = $1`, th.member[agent])
	assert.Nil(t, lock(agent).SenderRole, "a member who left has no active membership")

	// An owner added by someone did not found the thread.
	exec(`update im_thread.thread_dialog set deleted_at = null, thread_role = $1 where id = $2`, int(model.RoleOwner), th.member[agent])

	state = lock(agent)
	assert.False(t, state.SenderIsCustomer(), "an owner added by someone is not the customer")

	// The customer who left has no active membership; the thread keeps its
	// conversations.
	exec(`update im_thread.thread_dialog set deleted_at = now() where id = $1`, th.member[customer])

	state = lock(customer)
	assert.Nil(t, state.SenderRole, "the customer has no active membership")
	assert.True(t, state.HasConversations())

	// The owner bot's membership is read active or not: the thread it founded
	// keeps its conversations after the bot left.
	exec(`update im_thread.thread_dialog set deleted_at = now() where id = $1`, th.member[bot])
	assert.True(t, lock(customer).HasConversations(), "the owner bot left the thread it founded")

	// A bot added later to a thread founded by people is its owner bot, but
	// not a founder.
	exec(`update im_thread.thread_dialog set thread_role = $1, invited_by = $2 where id = $3`, int(model.RoleMember), th.member[customer], th.member[bot])

	state = lock(customer)
	require.NotNil(t, state.OwnerBotRole)
	assert.Equal(t, model.RoleMember, *state.OwnerBotRole)
	assert.False(t, state.HasConversations(), "the owner bot was added later")

	_, err = s.LockThread(ctx, th.id, int(itDomainID)-1, customer)
	assert.Equal(t, codes.NotFound, errors.Code(err), "a thread of another domain is not found")

	_, err = s.LockThread(ctx, uuid.New(), int(itDomainID), customer)
	assert.Equal(t, codes.NotFound, errors.Code(err))
}

// ResolveThread returns who invited each member and the owner bot, which
// /close reads to tell the customer from an owner someone added.
func TestThreadStore_ResolveThreadMembersInvitedBy_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	customer, agent := uuid.New(), uuid.New()
	th := newITThread(t, tx, customer, agent)

	_, err := tx.Exec(t.Context(), `update im_thread.thread_dialog set invited_by = $1 where id = $2`, th.member[customer], th.member[agent])
	require.NoError(t, err)

	_, err = tx.Exec(t.Context(), `update im_thread.thread set owner_bot_id = $1 where id = $2`, th.member[agent], th.id)
	require.NoError(t, err)

	thread, err := NewThreadStore(tx).ResolveThread(t.Context(), model.ResolveThreadQuery{
		From: shared.Peer{ID: customer, Type: shared.PeerContact},
		To:   shared.Peer{ID: th.id, Type: shared.PeerThread},
	})
	require.NoError(t, err)
	require.NotNil(t, thread)

	invitedBy := map[uuid.UUID]*uuid.UUID{}
	for _, m := range thread.Members {
		invitedBy[m.ContactID] = m.InvitedBy
	}

	assert.Equal(t, map[uuid.UUID]*uuid.UUID{customer: nil, agent: ptrTo(th.member[customer])}, invitedBy)
	assert.Equal(t, ptrTo(th.member[agent]), thread.OwnerBotID, "and the thread's owner bot")
}

// A member who already left is not removed a second time.
func TestThreadDialogStore_DeleteLeftMember_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	agent := uuid.New()
	th := newITThread(t, tx, uuid.New(), agent)
	s := NewThreadDialogStore(tx)

	first, second := "client_leave", "member_removed"
	require.NoError(t, s.Delete(t.Context(), th.member[agent], &first))

	err := s.Delete(t.Context(), th.member[agent], &second)
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, errors.Code(err))

	var reason *string
	require.NoError(t, tx.QueryRow(t.Context(), `select leave_reason from im_thread.thread_dialog where id = $1`, th.member[agent]).Scan(&reason))
	assert.Equal(t, &first, reason, "the first leave reason stays")
}

func ptrTo[T any](v T) *T { return &v }
