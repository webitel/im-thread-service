package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
)

// fakeBotControlStore captures Push/Pop calls and returns configurable results.
type fakeBotControlStore struct {
	prevEntry   *model.BotControlStackEntry   // Prev field of BotControlPushResult
	newTopEntry *model.BotControlStackEntry   // returned by Pop (new top after removal)
	stackResult []*model.BotControlStackEntry // returned by GetStack

	clearedMemberID *uuid.UUID // returned by ClearController

	lastPushTransition model.BotControlTransition
	pushTransitions    []model.BotControlTransition
	memberContacts     map[uuid.UUID]uuid.UUID
	lastPopMemberID    uuid.UUID
	lastPopReason      model.BotControlReason
	popCalls           int
	clearCalls         int

	pushCalls                 int
	setControllerCalls        int
	lastSetControllerMemberID uuid.UUID

	restoreEntry   *model.BotControlStackEntry
	restoreGranted bool
	restoreCalls   int
}

func (f *fakeBotControlStore) Push(_ context.Context, transition model.BotControlTransition) (*model.BotControlPushResult, error) {
	prev := f.prevEntry
	if prev == nil && len(f.pushTransitions) > 0 {
		top := f.pushTransitions[len(f.pushTransitions)-1].NewMemberID
		prev = &model.BotControlStackEntry{ThreadID: transition.ThreadID, MemberID: &top, ContactID: f.memberContacts[top], Position: len(f.pushTransitions) - 1}
	}

	f.pushCalls++
	f.lastPushTransition = transition
	f.pushTransitions = append(f.pushTransitions, transition)

	return &model.BotControlPushResult{Prev: prev}, nil
}

func (f *fakeBotControlStore) Pop(_ context.Context, _, memberID uuid.UUID, reason model.BotControlReason, _ *uuid.UUID) (*model.BotControlStackEntry, error) {
	f.popCalls++
	f.lastPopMemberID = memberID
	f.lastPopReason = reason

	// The popped member leaves the stack a later GetStack reports.
	left := make([]*model.BotControlStackEntry, 0, len(f.stackResult))

	for _, e := range f.stackResult {
		if e.MemberID == nil || *e.MemberID != memberID {
			left = append(left, e)
		}
	}

	f.stackResult = left

	return f.newTopEntry, nil
}

func (f *fakeBotControlStore) GetStack(_ context.Context, _ uuid.UUID) ([]*model.BotControlStackEntry, error) {
	return f.stackResult, nil
}

func (f *fakeBotControlStore) ClearController(_ context.Context, _ uuid.UUID) (*uuid.UUID, error) {
	f.clearCalls++

	return f.clearedMemberID, nil
}

func (f *fakeBotControlStore) SetController(_ context.Context, _, memberID uuid.UUID) error {
	f.setControllerCalls++
	f.lastSetControllerMemberID = memberID

	return nil
}

func (f *fakeBotControlStore) RestoreController(_ context.Context, _ uuid.UUID) (*model.BotControlStackEntry, bool, error) {
	f.restoreCalls++

	return f.restoreEntry, f.restoreGranted, nil
}

var _ store.BotControlStore = (*fakeBotControlStore)(nil)

// findGrantedEvent returns the first BotControlGranted event from outbox, nil if absent.
func findGrantedEvent(outbox *fakeOutboxStore) *event.BotControlGranted {
	for _, pub := range outbox.published {
		if e, ok := pub.event.(*event.BotControlGranted); ok {
			return e
		}
	}

	return nil
}

// fakeContactInfo returns a fixed sub for any contact, keyed by contact id.
type fakeContactInfo struct {
	subs map[uuid.UUID]int64
}

func (f *fakeContactInfo) IsBot(_ context.Context, _ uuid.UUID, _ int) (bool, error) {
	return false, nil
}

func (f *fakeContactInfo) GetSub(_ context.Context, contactID uuid.UUID, _ int) (*int64, error) {
	if sub, ok := f.subs[contactID]; ok {
		return &sub, nil
	}

	//nolint:nilnil // absent sub is legitimately (nil, nil), matching the provider contract
	return nil, nil
}

var _ ContactInfoProvider = (*fakeContactInfo)(nil)

// findReleasedEvent returns the first BotControlReleased event from outbox, nil if absent.
func findReleasedEvent(outbox *fakeOutboxStore) *event.BotControlReleased {
	for _, pub := range outbox.published {
		if e, ok := pub.event.(*event.BotControlReleased); ok {
			return e
		}
	}

	return nil
}

func TestAddMember_BotContact_PushesStackAndPublishesBotControlEvents(t *testing.T) {
	threadID := uuid.New()
	initiatorContactID := uuid.New()
	initiatorMemberID := uuid.New()
	botContactID := uuid.New()

	prevMemberID := uuid.New()
	prevEntry := &model.BotControlStackEntry{
		ID: uuid.New(), ThreadID: threadID, MemberID: &prevMemberID, Position: 0,
	}

	botControl := &fakeBotControlStore{prevEntry: prevEntry}
	outboxStore := &fakeOutboxStore{}

	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel:   shared.BaseModel{ID: initiatorMemberID, DomainID: 1},
				ContactID:   initiatorContactID,
				ThreadID:    threadID,
				ThreadRole:  model.RoleOwner,
				Permissions: model.ThreadPermissions{CanAddMembers: true},
				Settings:    model.BaseThreadSetting{Title: "Test"},
			},
		},
		quickViewResult: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: initiatorMemberID}, ContactID: initiatorContactID, ThreadID: threadID},
		},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
		privacyChecker: fakePrivacyChecker{},
	}

	_, err := svc.AddMember(context.Background(), &dto.AddMemberRequest{
		ThreadID:           threadID,
		NewMemberContactID: botContactID,
		InitiatorContactID: initiatorContactID,
		NewMemberRole:      model.RoleMember,
		IsBot:              true,
	})

	require.NoError(t, err)

	// dialog created with correct bot flags
	require.NotNil(t, threadDialogStore.lastCreate)
	require.True(t, threadDialogStore.lastCreate.IsBot)
	require.True(t, threadDialogStore.lastCreate.AutoLeave, "bot added by operator must auto-leave by default")

	// Push called with correct transition
	require.Equal(t, threadID, botControl.lastPushTransition.ThreadID)
	require.Equal(t, model.BotControlReasonTransfer, botControl.lastPushTransition.Reason)

	// BotControlGranted published for new bot
	granted := findGrantedEvent(outboxStore)
	require.NotNil(t, granted, "BotControlGranted must be published for new bot")
	require.Equal(t, string(model.BotControlReasonTransfer), granted.Reason)
	require.False(t, granted.IsResume, "newly added bot starts fresh, not a resume")
	require.Equal(t, prevEntry.Position+1, granted.Position)
}

func TestAddMember_BotContact_AutoLeaveFalse_WhenExplicitlySet(t *testing.T) {
	threadID := uuid.New()
	initiatorMemberID := uuid.New()
	initiatorContactID := uuid.New()

	isTemp := false
	botControl := &fakeBotControlStore{}

	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel:   shared.BaseModel{ID: initiatorMemberID, DomainID: 1},
				ContactID:   initiatorContactID,
				ThreadID:    threadID,
				ThreadRole:  model.RoleOwner,
				Permissions: model.ThreadPermissions{CanAddMembers: true},
			},
		},
		quickViewResult: []*model.ThreadDialog{},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      &fakeMessageStore{},
			outboxStore:       &fakeOutboxStore{},
			botControlStore:   botControl,
		},
		privacyChecker: fakePrivacyChecker{},
	}

	_, err := svc.AddMember(context.Background(), &dto.AddMemberRequest{
		ThreadID:           threadID,
		NewMemberContactID: uuid.New(),
		InitiatorContactID: initiatorContactID,
		NewMemberRole:      model.RoleMember,
		IsBot:              true,
		AutoLeave:          &isTemp,
	})

	require.NoError(t, err)
	require.NotNil(t, threadDialogStore.lastCreate)
	require.False(t, threadDialogStore.lastCreate.AutoLeave, "explicit auto_leave=false must be respected")
}

func TestTransfer_BotContact_PushesStackAndPublishesBotControlEvents(t *testing.T) {
	threadID := uuid.New()
	initiatorContactID := uuid.New()
	initiatorMemberID := uuid.New()
	botContactID := uuid.New()

	prevMemberID := uuid.New()
	prevEntry := &model.BotControlStackEntry{
		ID: uuid.New(), ThreadID: threadID, MemberID: &prevMemberID, Position: 0,
	}

	botControl := &fakeBotControlStore{prevEntry: prevEntry}
	outboxStore := &fakeOutboxStore{}

	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel:   shared.BaseModel{ID: initiatorMemberID, DomainID: 1},
				ContactID:   initiatorContactID,
				ThreadID:    threadID,
				ThreadRole:  model.RoleOwner,
				Permissions: model.ThreadPermissions{CanAddMembers: true},
				Settings:    model.BaseThreadSetting{Title: "Test"},
			},
		},
		quickViewResult: []*model.ThreadDialog{},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
		privacyChecker: fakePrivacyChecker{},
	}

	newMemberID, err := svc.Transfer(context.Background(), &dto.TransferThreadRequest{
		ThreadID:           threadID,
		NewMemberContactID: botContactID,
		InitiatorContactID: initiatorContactID,
		NewMemberRole:      model.RoleMember,
		TargetIsBot:        true,
	})

	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, newMemberID)

	require.Equal(t, threadID, botControl.lastPushTransition.ThreadID)
	require.Equal(t, model.BotControlReasonTransfer, botControl.lastPushTransition.Reason)

	granted := findGrantedEvent(outboxStore)
	require.NotNil(t, granted)
	require.False(t, granted.IsResume)
}

// A bot handing the conversation off to a HUMAN agent must fully release bot control:
// Pop is called with reason=handoff and NO bot.control.granted is published — otherwise the
// owner bot would be re-woken and keep re-triggering (e.g. re-transferring) on every message
// while the agent handles the thread.
func TestTransfer_ToHumanAgent_ReleasesBotControlWithoutGrant(t *testing.T) {
	threadID := uuid.New()
	initiatorContactID := uuid.New()
	initiatorMemberID := uuid.New()
	agentContactID := uuid.New()

	// Pop returns nil (control released, no new controller) — the handoff case.
	botControl := &fakeBotControlStore{}
	outboxStore := &fakeOutboxStore{}

	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel:   shared.BaseModel{ID: initiatorMemberID, DomainID: 1},
				ContactID:   initiatorContactID,
				ThreadID:    threadID,
				ThreadRole:  model.RoleOwner,
				IsBot:       true, // initiator is the (owner) bot transferring out
				Permissions: model.ThreadPermissions{CanAddMembers: true},
				Settings:    model.BaseThreadSetting{Title: "Test"},
			},
		},
		quickViewResult: []*model.ThreadDialog{},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
		privacyChecker: fakePrivacyChecker{},
	}

	_, err := svc.Transfer(context.Background(), &dto.TransferThreadRequest{
		ThreadID:           threadID,
		NewMemberContactID: agentContactID,
		InitiatorContactID: initiatorContactID,
		NewMemberRole:      model.RoleMember,
		TargetIsBot:        false, // handing off to a human agent
	})
	require.NoError(t, err)

	require.Equal(t, model.BotControlReasonHandoff, botControl.lastPopReason,
		"handoff to a human agent must pop with reason=handoff")

	require.Nil(t, findGrantedEvent(outboxStore),
		"no bot.control.granted must be published when handing off to a human agent")
}

func TestRemoveMember_ActiveBot_PopsStackAndPublishesBotControlGrantedWithIsResume(t *testing.T) {
	threadID := uuid.New()
	botMemberID := uuid.New()
	botContactID := uuid.New()
	newTopMemberID := uuid.New()
	newTopContactID := uuid.New()

	newTop := &model.BotControlStackEntry{
		ID: uuid.New(), ThreadID: threadID, MemberID: &newTopMemberID, Position: 0,
	}
	botControl := &fakeBotControlStore{newTopEntry: newTop}
	outboxStore := &fakeOutboxStore{}

	threadDialogStore := &fakeThreadDialogStore{
		targetPair: &model.ThreadDialogExtended{
			BaseModel:  shared.BaseModel{ID: botMemberID, DomainID: 1},
			ContactID:  botContactID,
			ThreadID:   threadID,
			ThreadRole: model.RoleMember,
			IsBot:      true,
			AutoLeave:  true,
		},
		quickViewResult: []*model.ThreadDialog{},
		// GetFullView returns new top dialog for BotControlGranted
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel: shared.BaseModel{ID: newTopMemberID, DomainID: 1},
				ContactID: newTopContactID,
				ThreadID:  threadID,
			},
		},
	}

	tagHooks := &fakeTagHooks{}

	svc := &ThreadManagementService{
		tagHooks: tagHooks,
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
	}

	err := svc.RemoveMember(context.Background(), &dto.RemoveMemberRequest{
		TargetMemberID:     botMemberID,
		InitiatorContactID: uuid.Nil,
	})

	require.NoError(t, err)

	// Pop called with correct params
	require.Equal(t, botMemberID, botControl.lastPopMemberID)
	require.Equal(t, model.BotControlReasonRemoved, botControl.lastPopReason)

	// BotControlGranted published with is_resume=true for new top
	granted := findGrantedEvent(outboxStore)
	require.NotNil(t, granted, "BotControlGranted must be published when returning control")
	require.Equal(t, newTopMemberID, granted.MemberID)
	require.True(t, granted.IsResume, "returning control to previous bot must set is_resume=true")
	require.Equal(t, newTop.Position, granted.Position)

	require.Empty(t, tagHooks.left, "bots carry no tags to drop")
}

// TestRemoveMember_ControlReturnsToBot_GrantedCarriesLingeringOperators verifies that when
// control returns to a bot, the granted event lists the human operators still in the thread
// (non-bot, non-owner) with their sub, while the owner (client) and bots are excluded — so a
// consumer can RemoveMember the operators that a bot auto-leave would otherwise strand.
func TestRemoveMember_ControlReturnsToBot_GrantedCarriesLingeringOperators(t *testing.T) {
	threadID := uuid.New()
	botMemberID := uuid.New()
	botContactID := uuid.New()
	newTopMemberID := uuid.New()
	newTopContactID := uuid.New()

	ownerMemberID := uuid.New()
	ownerContactID := uuid.New()
	operatorMemberID := uuid.New()
	operatorContactID := uuid.New()
	operatorSub := int64(4242)

	newTop := &model.BotControlStackEntry{
		ID: uuid.New(), ThreadID: threadID, MemberID: &newTopMemberID, Position: 0,
	}
	botControl := &fakeBotControlStore{newTopEntry: newTop}
	outboxStore := &fakeOutboxStore{}

	threadDialogStore := &fakeThreadDialogStore{
		targetPair: &model.ThreadDialogExtended{
			BaseModel:  shared.BaseModel{ID: botMemberID, DomainID: 1},
			ContactID:  botContactID,
			ThreadID:   threadID,
			ThreadRole: model.RoleMember,
			IsBot:      true,
			AutoLeave:  true,
		},
		// Members still in the thread after the bot is popped: the resuming bot,
		// the owner (client) and one human operator.
		quickViewResult: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: newTopMemberID, DomainID: 1}, ContactID: newTopContactID, ThreadID: threadID, ThreadRole: model.RoleMember, IsBot: true},
			{BaseModel: shared.BaseModel{ID: ownerMemberID, DomainID: 1}, ContactID: ownerContactID, ThreadID: threadID, ThreadRole: model.RoleOwner},
			{BaseModel: shared.BaseModel{ID: operatorMemberID, DomainID: 1}, ContactID: operatorContactID, ThreadID: threadID, ThreadRole: model.RoleAdmin},
		},
		fullViewResult: []*model.ThreadDialogExtended{
			{BaseModel: shared.BaseModel{ID: newTopMemberID, DomainID: 1}, ContactID: newTopContactID, ThreadID: threadID},
		},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
		contactInfo: &fakeContactInfo{subs: map[uuid.UUID]int64{operatorContactID: operatorSub}},
	}

	err := svc.RemoveMember(context.Background(), &dto.RemoveMemberRequest{
		TargetMemberID:     botMemberID,
		InitiatorContactID: uuid.Nil,
	})

	require.NoError(t, err)

	granted := findGrantedEvent(outboxStore)
	require.NotNil(t, granted)
	require.Equal(t, newTopMemberID, granted.MemberID)

	// Only the human operator is listed — owner (client) and bots are excluded.
	require.Len(t, granted.Agents, 1, "only the lingering operator must be listed")
	require.Equal(t, operatorMemberID, granted.Agents[0].MemberID)
	require.NotNil(t, granted.Agents[0].Sub)
	require.Equal(t, operatorSub, *granted.Agents[0].Sub)
}

func TestCompleteBotControl_PopsStackAndPublishesGrantedWithIsResume(t *testing.T) {
	threadID := uuid.New()
	botMemberID := uuid.New()
	newTopMemberID := uuid.New()
	newTopContactID := uuid.New()

	newTop := &model.BotControlStackEntry{
		ID: uuid.New(), ThreadID: threadID, MemberID: &newTopMemberID, Position: 0,
	}
	botControl := &fakeBotControlStore{
		newTopEntry: newTop,
		// GetStack must return botMemberID as the top so the active-controller check passes.
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &botMemberID, Position: 1},
		},
	}
	outboxStore := &fakeOutboxStore{}

	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel: shared.BaseModel{ID: newTopMemberID, DomainID: 1},
				ContactID: newTopContactID,
				ThreadID:  threadID,
			},
		},
	}

	mockThreadStore := &fakeThreadStore{
		getResult: &model.Thread{
			ID:         threadID,
			OwnerBotID: nil, // Перевірка ownerBotID != req.MemberID пройде успішно
		},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
			threadStore:       mockThreadStore,
		},
	}

	err := svc.CompleteBotControl(context.Background(), &dto.CompleteBotControlRequest{
		ThreadID: threadID,
		MemberID: botMemberID,
		DomainID: 1,
	})

	require.NoError(t, err)

	// Pop called with completed reason
	require.Equal(t, botMemberID, botControl.lastPopMemberID)
	require.Equal(t, model.BotControlReasonCompleted, botControl.lastPopReason)

	// BotControlGranted with is_resume=true for new top
	granted := findGrantedEvent(outboxStore)
	require.NotNil(t, granted)
	require.Equal(t, newTopMemberID, granted.MemberID)
	require.True(t, granted.IsResume)
	require.Equal(t, newTop.Position, granted.Position)
}

// TestCompleteBotControl_TransientToOwner_NoGrant_KeepsController covers the regression fix:
// when a transient (auto_leave) bot completes and control falls back to the OWNER bot, no
// BotControlGranted must be published and the controller must NOT be cleared. Pop leaves
// bot_controller_id pointing at the owner, so the next inbound customer message is routed to
// it and flow_manager starts the owner schema from scratch via nodeMessage — instead of the
// owner speaking the instant the transient bot leaves.
func TestCompleteBotControl_TransientToOwner_NoGrant_KeepsController(t *testing.T) {
	threadID := uuid.New()
	transientMemberID := uuid.New()
	ownerBotMemberID := uuid.New()

	// After popping the transient, control falls back to the owner bot.
	newTop := &model.BotControlStackEntry{
		ID: uuid.New(), ThreadID: threadID, MemberID: &ownerBotMemberID, Position: 0,
	}
	botControl := &fakeBotControlStore{
		newTopEntry: newTop,
		// GetStack returns the transient as the active controller so the check passes.
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &transientMemberID, Position: 1},
		},
	}
	outboxStore := &fakeOutboxStore{}

	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel: shared.BaseModel{ID: ownerBotMemberID, DomainID: 1},
				ThreadID:  threadID,
			},
		},
	}

	mockThreadStore := &fakeThreadStore{
		getResult: &model.Thread{
			ID:         threadID,
			OwnerBotID: &ownerBotMemberID, // control returns to the owner bot
		},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
			threadStore:       mockThreadStore,
		},
	}

	err := svc.CompleteBotControl(context.Background(), &dto.CompleteBotControlRequest{
		ThreadID: threadID,
		MemberID: transientMemberID,
		DomainID: 1,
	})

	require.NoError(t, err)

	// Transient was popped with the completed reason.
	require.Equal(t, transientMemberID, botControl.lastPopMemberID)
	require.Equal(t, model.BotControlReasonCompleted, botControl.lastPopReason)

	// No grant: the owner must wake on the next message, not on completion.
	require.Nil(t, findGrantedEvent(outboxStore),
		"no BotControlGranted when control returns to the owner bot")

	// Controller kept (not cleared) so the message routes to the owner.
	require.Zero(t, botControl.clearCalls,
		"controller must stay pointing at the owner, not be cleared to NULL")
}

func TestCompleteBotControl_EmptyStack_OnlyPublishesReleased(t *testing.T) {
	threadID := uuid.New()
	botMemberID := uuid.New()

	// Pop returns nil = stack becomes empty after this bot completes.
	// GetStack must still return botMemberID as the current top before Pop.
	botControl := &fakeBotControlStore{
		newTopEntry: nil,
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &botMemberID, Position: 0},
		},
	}
	outboxStore := &fakeOutboxStore{}

	mockThreadStore := &fakeThreadStore{
		getResult: &model.Thread{
			ID:         threadID,
			OwnerBotID: nil,
		},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
			threadStore:       mockThreadStore,
		},
	}

	err := svc.CompleteBotControl(context.Background(), &dto.CompleteBotControlRequest{
		ThreadID: threadID,
		MemberID: botMemberID,
		DomainID: 1,
	})

	require.NoError(t, err)

	granted := findGrantedEvent(outboxStore)
	require.Nil(t, granted, "no BotControlGranted when stack is empty")
}

// TestReleaseBotControl_SingleBot_PublishesReleasedOnly covers /close on a single-bot thread:
// the stack empties (Pop returns nil), so only a released(client_leave) event fires and control
// is fully dropped (no granted). This is the state that lets ensureBotControl re-arm /close later.
func TestReleaseBotControl_SingleBot_PublishesReleasedOnly(t *testing.T) {
	threadID := uuid.New()
	botMemberID := uuid.New()
	botContactID := uuid.New()
	initiatorMemberID := uuid.New()

	// Pop returns nil = /close empties the stack (single-bot direct thread).
	botControl := &fakeBotControlStore{
		newTopEntry: nil,
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &botMemberID, ContactID: botContactID, Position: 0},
		},
	}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
	}

	err := svc.ReleaseBotControl(context.Background(), svc.uow, &dto.ReleaseBotControlRequest{
		ThreadID:          threadID,
		InitiatorMemberID: initiatorMemberID,
		DomainID:          1,
	})
	require.NoError(t, err)

	// Pop invoked once for the active bot with client_leave reason.
	require.Equal(t, 1, botControl.popCalls)
	require.Equal(t, botMemberID, botControl.lastPopMemberID)
	require.Equal(t, model.BotControlReasonClientLeave, botControl.lastPopReason)

	// released published with client_leave and no next member.
	released := findReleasedEvent(outboxStore)
	require.NotNil(t, released, "BotControlReleased must be published on /close")
	require.Equal(t, string(model.BotControlReasonClientLeave), released.Reason)
	require.Equal(t, botMemberID, released.MemberID)
	require.Nil(t, released.NextMemberID, "no next controller when the last bot is closed")

	// No granted — the bot is fully stopped, not handed back to the owner bot.
	require.Nil(t, findGrantedEvent(outboxStore), "no BotControlGranted when the last bot is closed")
}

// TestReleaseBotControl_BotBelow_ReturnsControlWithGranted covers /close when another bot remains
// below the active one on the stack: control transitions to that bot (granted, is_resume=true),
// which is the pre-existing multi-bot behavior and must be preserved.
func TestReleaseBotControl_BotBelow_ReturnsControlWithGranted(t *testing.T) {
	threadID := uuid.New()
	botMemberID := uuid.New()
	botContactID := uuid.New()
	newTopMemberID := uuid.New()
	newTopContactID := uuid.New()

	newTop := &model.BotControlStackEntry{
		ID: uuid.New(), ThreadID: threadID, MemberID: &newTopMemberID, ContactID: newTopContactID, Position: 0,
	}
	botControl := &fakeBotControlStore{
		newTopEntry: newTop,
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &newTopMemberID, Position: 0},
			{MemberID: &botMemberID, ContactID: botContactID, Position: 1},
		},
	}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
	}

	err := svc.ReleaseBotControl(context.Background(), svc.uow, &dto.ReleaseBotControlRequest{
		ThreadID: threadID,
		DomainID: 1,
	})
	require.NoError(t, err)

	// Pop targets the active (top) bot with client_leave.
	require.Equal(t, botMemberID, botControl.lastPopMemberID)
	require.Equal(t, model.BotControlReasonClientLeave, botControl.lastPopReason)

	released := findReleasedEvent(outboxStore)
	require.NotNil(t, released)
	require.NotNil(t, released.NextMemberID)
	require.Equal(t, newTopMemberID, *released.NextMemberID)

	granted := findGrantedEvent(outboxStore)
	require.NotNil(t, granted, "control returns to the bot below on /close")
	require.Equal(t, newTopMemberID, granted.MemberID)
	require.True(t, granted.IsResume)
}

// TestReleaseBotControl_EmptyStack_NoOp verifies /close is idempotent: with no active bot on the
// stack it does nothing — no Pop, no released, no granted.
func TestReleaseBotControl_EmptyStack_NoOp(t *testing.T) {
	botControl := &fakeBotControlStore{stackResult: nil}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
	}

	err := svc.ReleaseBotControl(context.Background(), svc.uow, &dto.ReleaseBotControlRequest{
		ThreadID: uuid.New(),
		DomainID: 1,
	})
	require.NoError(t, err)

	require.Equal(t, 0, botControl.popCalls, "no Pop when there is no active bot")
	require.Nil(t, findReleasedEvent(outboxStore))
	require.Nil(t, findGrantedEvent(outboxStore))
}

// TestReleaseBotControl_DivergedState_ClearsControllerAndPublishesReleased covers the case where
// the stack is empty but the thread still has a bot_controller_id (legacy data / owner-bot
// fallback): /close must clear it and publish released so the running schema is stopped.
func TestReleaseBotControl_DivergedState_ClearsControllerAndPublishesReleased(t *testing.T) {
	threadID := uuid.New()
	controllerID := uuid.New()

	botControl := &fakeBotControlStore{
		stackResult:     nil,           // stack empty
		clearedMemberID: &controllerID, // ...but a controller lingers on the thread
	}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
	}

	err := svc.ReleaseBotControl(context.Background(), svc.uow, &dto.ReleaseBotControlRequest{
		ThreadID: threadID,
		DomainID: 1,
	})
	require.NoError(t, err)

	require.Equal(t, 1, botControl.clearCalls, "diverged state must clear the lingering controller")
	require.Equal(t, 0, botControl.popCalls, "diverged path must not Pop")

	released := findReleasedEvent(outboxStore)
	require.NotNil(t, released, "released must fire so the running schema is stopped")
	require.Equal(t, controllerID, released.MemberID)
	require.Equal(t, string(model.BotControlReasonClientLeave), released.Reason)
	require.Nil(t, released.NextMemberID)

	require.Nil(t, findGrantedEvent(outboxStore), "nothing to grant when clearing a diverged controller")
}

// releasedEvents returns every BotControlReleased event from outbox, in order.
func releasedEvents(outbox *fakeOutboxStore) []*event.BotControlReleased {
	var out []*event.BotControlReleased

	for _, pub := range outbox.published {
		if e, ok := pub.event.(*event.BotControlReleased); ok {
			out = append(out, e)
		}
	}

	return out
}

// TestReleaseBotControl_All_ReleasesEveryBot covers the customer's /close with a transient bot
// over the owner bot: both leave the stack, top first, each release is announced with
// client_leave and control is granted to neither.
func TestReleaseBotControl_All_ReleasesEveryBot(t *testing.T) {
	threadID := uuid.New()
	ownerBotID, transientID := uuid.New(), uuid.New()

	botControl := &fakeBotControlStore{
		// What Pop reports once the transient bot is gone: the owner bot below it.
		newTopEntry: &model.BotControlStackEntry{ThreadID: threadID, MemberID: &ownerBotID},
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &ownerBotID, Position: 0},
			{MemberID: &transientID, Position: 1},
		},
	}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
	}

	err := svc.ReleaseBotControl(context.Background(), svc.uow, &dto.ReleaseBotControlRequest{
		ThreadID: threadID,
		DomainID: 1,
		All:      true,
	})
	require.NoError(t, err)

	require.Equal(t, 2, botControl.popCalls)
	require.Equal(t, ownerBotID, botControl.lastPopMemberID, "the owner bot leaves the stack last")
	require.Equal(t, model.BotControlReasonClientLeave, botControl.lastPopReason)
	require.Empty(t, botControl.stackResult)

	released := releasedEvents(outboxStore)
	require.Len(t, released, 2)
	require.Equal(t, transientID, released[0].MemberID, "the top bot is released first")
	require.Equal(t, ownerBotID, released[1].MemberID)

	for _, e := range released {
		require.Equal(t, string(model.BotControlReasonClientLeave), e.Reason)
		require.Nil(t, e.NextMemberID, "control goes to no bot")
	}

	require.Nil(t, findGrantedEvent(outboxStore), "the owner bot below is not granted control")
}

// TestReleaseBotControl_All_OwnerBotOffStack_PublishesReleased covers the customer's /close while
// no bot is on the stack or in control, as when the owner bot took control back off the stack and
// then waits under an agent: its release is still announced, so the waiting schema is stopped.
func TestReleaseBotControl_All_OwnerBotOffStack_PublishesReleased(t *testing.T) {
	threadID := uuid.New()
	ownerBotID, ownerBotContactID := uuid.New(), uuid.New()

	const ownerBotSub = int64(42)

	botControl := &fakeBotControlStore{stackResult: nil}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks:    &fakeTagHooks{},
		contactInfo: &fakeContactInfo{subs: map[uuid.UUID]int64{ownerBotContactID: ownerBotSub}},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
			threadStore: &fakeThreadStore{getResult: &model.Thread{
				ID:         threadID,
				DomainID:   1,
				OwnerBotID: &ownerBotID,
				Members: []*model.ThreadDialog{
					{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: uuid.New(), ThreadRole: model.RoleOwner},
					{BaseModel: shared.BaseModel{ID: ownerBotID}, ContactID: ownerBotContactID, ThreadRole: model.RoleOwner, IsBot: true},
				},
			}},
		},
	}

	err := svc.ReleaseBotControl(context.Background(), svc.uow, &dto.ReleaseBotControlRequest{
		ThreadID: threadID,
		DomainID: 1,
		All:      true,
	})
	require.NoError(t, err)

	require.Equal(t, 0, botControl.popCalls, "nothing on the stack to pop")

	released := releasedEvents(outboxStore)
	require.Len(t, released, 1, "the owner bot is told the customer left")
	require.Equal(t, ownerBotID, released[0].MemberID)
	require.Equal(t, string(model.BotControlReasonClientLeave), released[0].Reason)
	require.Nil(t, released[0].NextMemberID)
	require.NotNil(t, released[0].Sub, "the owner bot's contact is resolved from the thread members")
	require.Equal(t, ownerBotSub, *released[0].Sub)

	require.Nil(t, findGrantedEvent(outboxStore))
}

// TestReleaseBotControl_All_NoOwnerBot_NoOp covers the customer's /close in a thread that has no
// bot at all: there is nobody to announce.
func TestReleaseBotControl_All_NoOwnerBot_NoOp(t *testing.T) {
	threadID := uuid.New()

	botControl := &fakeBotControlStore{stackResult: nil}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
			threadStore:       &fakeThreadStore{getResult: &model.Thread{ID: threadID, DomainID: 1}},
		},
	}

	err := svc.ReleaseBotControl(context.Background(), svc.uow, &dto.ReleaseBotControlRequest{
		ThreadID: threadID,
		DomainID: 1,
		All:      true,
	})
	require.NoError(t, err)

	require.Equal(t, 0, botControl.popCalls)
	require.Empty(t, outboxStore.published)
}

// TestCompleteBotControl_OwnerBot_NoOp covers the owner bot trying to complete/leave bot control.
// The owner is the permanent controller and must never leave: CompleteBotControl treats it as a
// no-op (returns nil, not an error) and leaves everything intact — controller NOT cleared, stack
// NOT popped, no granted event. Keeping bot_controller_id pointing at the owner is what lets the
// next customer message wake it again. Returning nil instead of a Forbidden error avoids the
// spurious ERROR log flow_manager emitted on every normal owner-flow end.
func TestCompleteBotControl_OwnerBot_NoOp(t *testing.T) {
	threadID := uuid.New()
	ownerMemberID := uuid.New()

	botControl := &fakeBotControlStore{
		// Owner is the sole controller: it is the top of the stack.
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &ownerMemberID, Position: 0},
		},
	}
	outboxStore := &fakeOutboxStore{}

	mockThreadStore := &fakeThreadStore{
		getResult: &model.Thread{
			ID:         threadID,
			OwnerBotID: &ownerMemberID, // the completing member IS the owner bot
		},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
			threadStore:       mockThreadStore,
		},
	}

	err := svc.CompleteBotControl(context.Background(), &dto.CompleteBotControlRequest{
		ThreadID: threadID,
		MemberID: ownerMemberID,
		DomainID: 1,
	})

	require.NoError(t, err, "owner bot completion must be a silent no-op")
	require.Equal(t, 0, botControl.clearCalls, "owner completion must NOT clear the controller")
	require.Equal(t, 0, botControl.popCalls, "owner must never be popped from the stack")
	require.Nil(t, findGrantedEvent(outboxStore), "no granted on an owner completion no-op")
}

// TestCompleteBotControl_NonActiveBot_PopsWithoutGrant is the core of the chained-transfer fix.
// A transient bot that already handed control onward (via a joinQueue transfer that pushed the
// next bot on top) finishes its schema and calls CompleteBotControl. By then it is NOT the active
// controller — a newer bot sits on top. It must still be removed from the stack (its auto_leave
// dialog soft-deleted by Pop), but NO grant may be published: the running top bot keeps control.
// Without this, chains of 2+ transfers leave intermediate bots stuck in the thread forever.
func TestCompleteBotControl_NonActiveBot_PopsWithoutGrant(t *testing.T) {
	threadID := uuid.New()
	ownerMemberID := uuid.New()
	transientMemberID := uuid.New() // the bot completing — no longer the top
	activeTopMemberID := uuid.New() // the bot that took control via the later transfer

	// Pop returns the active top (unchanged) — the store keeps bot_controller_id on it.
	botControl := &fakeBotControlStore{
		newTopEntry: &model.BotControlStackEntry{
			ID: uuid.New(), ThreadID: threadID, MemberID: &activeTopMemberID, Position: 2,
		},
		// Ascending by position: owner(0) < transient(1) < activeTop(2). Top = activeTop.
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &ownerMemberID, Position: 0},
			{MemberID: &transientMemberID, Position: 1},
			{MemberID: &activeTopMemberID, Position: 2},
		},
	}
	outboxStore := &fakeOutboxStore{}

	mockThreadStore := &fakeThreadStore{
		getResult: &model.Thread{ID: threadID, OwnerBotID: &ownerMemberID},
	}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
			threadStore:       mockThreadStore,
		},
	}

	err := svc.CompleteBotControl(context.Background(), &dto.CompleteBotControlRequest{
		ThreadID: threadID,
		MemberID: transientMemberID,
		DomainID: 1,
	})

	require.NoError(t, err)

	// The intermediate bot is popped (its auto_leave dialog gets soft-deleted by Pop).
	require.Equal(t, 1, botControl.popCalls, "the non-active bot must still be removed from the stack")
	require.Equal(t, transientMemberID, botControl.lastPopMemberID)
	require.Equal(t, model.BotControlReasonCompleted, botControl.lastPopReason)

	// But control must NOT change hands — the top bot is still running.
	require.Nil(t, findGrantedEvent(outboxStore),
		"no grant when a non-active bot completes: the active controller keeps control")
	require.Equal(t, 0, botControl.clearCalls, "controller must not be cleared")
}

// TestCompleteBotControl_MemberNotOnStack_NoOp verifies idempotency: a duplicate or stale
// CompleteBotControl for a member no longer on the stack does nothing — no Pop, no grant.
func TestCompleteBotControl_MemberNotOnStack_NoOp(t *testing.T) {
	threadID := uuid.New()
	otherMemberID := uuid.New()
	goneMemberID := uuid.New() // already removed from the stack

	botControl := &fakeBotControlStore{
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &otherMemberID, Position: 0},
		},
	}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
			threadStore:       &fakeThreadStore{getResult: &model.Thread{ID: threadID}},
		},
	}

	err := svc.CompleteBotControl(context.Background(), &dto.CompleteBotControlRequest{
		ThreadID: threadID,
		MemberID: goneMemberID,
		DomainID: 1,
	})

	require.NoError(t, err)
	require.Equal(t, 0, botControl.popCalls, "a member not on the stack must not be popped")
	require.Nil(t, findGrantedEvent(outboxStore))
}

// TestCompleteBotControl_TrulyEmptyStack_NoOp verifies a late completion after the stack fully
// cleared is a silent no-op.
func TestCompleteBotControl_TrulyEmptyStack_NoOp(t *testing.T) {
	threadID := uuid.New()
	botControl := &fakeBotControlStore{stackResult: nil}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
			threadStore:       &fakeThreadStore{getResult: &model.Thread{ID: threadID}},
		},
	}

	err := svc.CompleteBotControl(context.Background(), &dto.CompleteBotControlRequest{
		ThreadID: threadID,
		MemberID: uuid.New(),
		DomainID: 1,
	})

	require.NoError(t, err)
	require.Equal(t, 0, botControl.popCalls)
	require.Nil(t, findGrantedEvent(outboxStore))
}

// TestEnsureBotControl_ExistingStack_ReGrantsWithoutPush covers the restart path: a thread whose
// owner bot is still on the stack but idle (bot_controller_id was cleared). ensureBotControl must
// re-point the controller at the existing top via SetController (NOT push a duplicate entry) and
// publish a granted event so flow_manager starts a fresh schema.
func TestEnsureBotControl_ExistingStack_ReGrantsWithoutPush(t *testing.T) {
	threadID := uuid.New()
	ownerMemberID := uuid.New()
	ownerContactID := uuid.New()

	botControl := &fakeBotControlStore{
		// Owner still on the stack — the idle state left by CompleteBotControl.
		stackResult: []*model.BotControlStackEntry{
			{MemberID: &ownerMemberID, Position: 0},
		},
	}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
	}

	thread := &model.Thread{
		ID: threadID,
		Members: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: ownerMemberID, DomainID: 1}, ContactID: ownerContactID, IsBot: true},
		},
	}

	err := svc.ensureBotControl(context.Background(), thread, 1)

	require.NoError(t, err)
	require.Equal(t, 1, botControl.setControllerCalls, "must re-point controller at existing top")
	require.Equal(t, ownerMemberID, botControl.lastSetControllerMemberID)
	require.Equal(t, 0, botControl.pushCalls, "must not push a duplicate entry for the owner already on the stack")

	granted := findGrantedEvent(outboxStore)
	require.NotNil(t, granted, "granted must fire so flow_manager restarts the schema")
	require.Equal(t, ownerMemberID, granted.MemberID)
	require.False(t, granted.IsResume, "a fresh restart is an initial grant, not a resume")
}

// After the customer's /close emptied the stack, the owner bot takes control
// back even when another bot is listed first among the members.
func TestEnsureBotControl_EmptyStack_PushesOwnerBot(t *testing.T) {
	ownerMemberID, otherBotID := uuid.New(), uuid.New()
	botControl := &fakeBotControlStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: &fakeThreadDialogStore{},
			messageStore:      &fakeMessageStore{},
			outboxStore:       &fakeOutboxStore{},
			botControlStore:   botControl,
		},
	}

	thread := &model.Thread{
		ID:         uuid.New(),
		OwnerBotID: &ownerMemberID,
		Members: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: otherBotID, DomainID: 1}, ContactID: uuid.New(), IsBot: true},
			{BaseModel: shared.BaseModel{ID: ownerMemberID, DomainID: 1}, ContactID: uuid.New(), IsBot: true, ThreadRole: model.RoleOwner},
		},
	}

	require.NoError(t, svc.ensureBotControl(context.Background(), thread, 1))
	require.Equal(t, 1, botControl.pushCalls)
	require.Equal(t, ownerMemberID, botControl.lastPushTransition.NewMemberID)
}
