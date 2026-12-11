package model

import (
	"time"

	"github.com/google/uuid"
)

// ThreadMerge records a direct thread absorbed into a survivor thread by a
// contact merge: the absorbed thread is closed and its history is shown in
// the survivor.
type ThreadMerge struct {
	AbsorbedThreadID uuid.UUID `db:"absorbed_thread_id"`
	SurvivorThreadID uuid.UUID `db:"survivor_thread_id"`
	DomainID         int       `db:"domain_id"`
	SourceContactID  uuid.UUID `db:"source_contact_id"`
	TargetContactID  uuid.UUID `db:"target_contact_id"`
	MergedAt         time.Time `db:"merged_at"`
}

// ThreadMergeSource is a direct thread membership of the source (guest)
// contact that a contact merge hands over to the target contact.
type ThreadMergeSource struct {
	ThreadID uuid.UUID `db:"thread_id"`
	// DialogID is the source contact's membership in the thread.
	DialogID uuid.UUID `db:"dialog_id"`
	// HandedOver is true when the membership was already handed over by an
	// earlier merge (left with leave reason identity_linked).
	HandedOver bool `db:"handed_over"`
	// BotContactID is the contact of the thread's owner bot; nil without one.
	BotContactID *uuid.UUID `db:"bot_contact_id"`
	// Kind of the thread: only a direct thread may absorb older threads.
	Kind ThreadKind `db:"kind"`
}

// ThreadMergeResult is the outcome of handing over one source thread.
type ThreadMergeResult struct {
	SurvivorThreadID  uuid.UUID
	AbsorbedThreadIDs []uuid.UUID
	// AlreadyDone is true when an earlier call already handed the thread over.
	AlreadyDone bool
}

// Leave reasons (thread_dialog.leave_reason) written by a contact merge.
const (
	// LeaveReasonIdentityLinked: the guest's membership was handed over to the
	// authenticated contact it was linked to.
	LeaveReasonIdentityLinked = "identity_linked"
	// LeaveReasonThreadMerged: the thread was absorbed into the survivor.
	LeaveReasonThreadMerged = "thread_merged"
)
