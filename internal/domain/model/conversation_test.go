package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestConversation_IsOpen(t *testing.T) {
	t.Parallel()

	closedAt := time.Now()

	assert.True(t, (&Conversation{}).IsOpen())
	assert.False(t, (&Conversation{ClosedAt: &closedAt}).IsOpen())
}
