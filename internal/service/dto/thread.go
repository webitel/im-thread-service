package dto

import (
	"github.com/google/uuid"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
)

type (
	EnsureDirectThreadRequest struct {
		DomainID int
		From     *shared.Peer
		To       *shared.Peer
		SendAs   *uuid.UUID
	}

	SearchThreadDialogRequest struct {
		DomainID int
		Kind     model.ThreadKind
		From     *shared.Peer
		To       *shared.Peer
	}

	CreateGroupRequest struct {
		Subject     string
		Description string
		MemberIDs   []string
	}

	ThreadGetRequest struct {
		ID       uuid.UUID
		DomainID int
		Fields   []string
		// CallerID is the contact requesting the thread. When set, the caller must be an
		// active member of the thread or own an active preview of it; otherwise PermissionDenied.
		// uuid.Nil = trusted internal call, no access check.
		CallerID uuid.UUID
	}

	ThreadSearchRequest struct {
		Fields       []string
		IDs          uuid.UUIDs
		DomainIDs    []int
		Kinds        []model.ThreadKind
		Owners       uuid.UUIDs
		Q            string
		QScope       model.ThreadSearchQueryScope
		SelfID       uuid.UUID
		ContactIDs   uuid.UUIDs
		Participants []ContactIdentity
		Tags         []string
		ExcludeTags  []string
		Unread       bool
		Queued       bool
		SystemCall   bool
		Size         int
		Sort         string
		Page         int
		Cursor       *model.Cursor
	}

	ContactIdentity struct {
		Sub string
		Iss string
	}

	SearchLeftRequest struct {
		Fields   []string
		MemberID uuid.UUID
		DomainID int
		Kinds    []model.ThreadKind
		Tags     []string
		IDs      []uuid.UUID
		Q        string
		QScope   model.ThreadSearchQueryScope
		Size     int
		Sort     string
		Page     int
	}

	UnreadSummaryRequest struct {
		SelfID   uuid.UUID
		DomainID int32
	}

	ThreadCountersRequest struct {
		SelfID   uuid.UUID
		DomainID int32
		Kinds    []model.ThreadKind
	}

	ThreadMembersResponse struct {
		Members uuid.UUIDs `db:"members"`
	}
)

type AddMemberRequest struct {
	ThreadID           uuid.UUID
	NewMemberContactID uuid.UUID
	InitiatorContactID uuid.UUID
	NewMemberRole      model.ThreadRole
	DomainID           int
	IsBot              bool
	AutoLeave          *bool
	// Queue is the call_center queue the member receives the thread through; nil when unknown.
	Queue *model.QueueInfo
	// SystemCall marks a trusted-orchestrator call: permission checks are skipped
	// while InitiatorContactID is still recorded as the system message sender.
	SystemCall bool
}

type RemoveMemberRequest struct {
	TargetMemberID     uuid.UUID
	InitiatorContactID uuid.UUID
	Reason             *string
	// SystemCall: see AddMemberRequest.SystemCall.
	SystemCall bool
}

// CompleteBotControlRequest is sent by flow_manager when a bot schema finishes execution.
// It signals that the bot voluntarily releases control (reason: completed).
type CompleteBotControlRequest struct {
	ThreadID uuid.UUID
	MemberID uuid.UUID
	DomainID int
	// ConversationID is the schema's conversation; nil means the open one.
	ConversationID *uuid.UUID
	Failed         bool
}

func (r *CompleteBotControlRequest) CloseReason() model.ConversationCloseReason {
	if r.Failed {
		return model.ConversationCloseReasonFlowErr
	}

	return model.ConversationCloseReasonFlowEnd
}

// ReleaseBotControlRequest is used when a user stops the active bot from the thread
type ReleaseBotControlRequest struct {
	ThreadID          uuid.UUID
	InitiatorMemberID uuid.UUID
	DomainID          int
	// All releases every bot and grants control to none; with no bot on the stack or
	// in control it announces the owner bot's release.
	All bool
}

type RemoveAgentsRequest struct {
	ThreadID           uuid.UUID
	DomainID           int
	InitiatorContactID uuid.UUID
	Reason             string
}

type HandBackToBotRequest struct {
	ThreadID           uuid.UUID
	InitiatorContactID uuid.UUID
	DomainID           int
}

type TakeOverFromBotRequest struct {
	ThreadID           uuid.UUID
	InitiatorContactID uuid.UUID
	DomainID           int
}

type SetCRMContactRequest struct {
	ThreadID           uuid.UUID
	InitiatorContactID uuid.UUID
	DomainID           int
	// CRMContactID is the Webitel CRM contact id; empty clears the selection.
	CRMContactID string
	// Source is how the operator chose the contact; unspecified means selected.
	Source model.CRMContactSource
	// LinkIMContact also links the thread's IM contact to the chosen CRM
	// contact. The gateway sets it only for callers who may write it.
	LinkIMContact bool
}

type TransferThreadRequest struct {
	ThreadID           uuid.UUID
	NewMemberContactID uuid.UUID
	InitiatorContactID uuid.UUID
	NewMemberRole      model.ThreadRole
	TargetIsBot        bool
	AutoLeave          *bool
	// Queue is the queue through which the target agent receives the thread; nil when unknown.
	Queue *model.QueueInfo
}

// MergeContactThreadsRequest hands the thread membership of a guest (source)
// contact over to the authenticated (target) contact it was linked to.
// Service-to-service only (gateway Account.LinkIdentity orchestration).
type MergeContactThreadsRequest struct {
	DomainID        int
	SourceContactID uuid.UUID
	TargetContactID uuid.UUID
	SourceSub       string
	SourceIss       string
	TargetSub       string
	TargetIss       string
	// TargetName is the target's display name, shown in the identity_linked message.
	TargetName string
	AppID      string
}

func NewSearchThreadRequest(domainID int, kind model.ThreadKind, from, to *shared.Peer) *SearchThreadDialogRequest {
	return &SearchThreadDialogRequest{
		DomainID: domainID,
		Kind:     kind,
		From:     from,
		To:       to,
	}
}
