package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConversationCloseReason_Valid(t *testing.T) {
	t.Parallel()

	for _, reason := range []ConversationCloseReason{
		ConversationCloseFlowEnd,
		ConversationCloseFlowErr,
		ConversationCloseClientLeave,
		ConversationCloseAgentLeave,
		ConversationCloseFlowLost,
	} {
		assert.True(t, reason.Valid(), reason)
	}

	for _, reason := range []ConversationCloseReason{"", "timeout", "FLOW_END", "flow_end "} {
		assert.False(t, reason.Valid(), "%q", reason)
	}
}
