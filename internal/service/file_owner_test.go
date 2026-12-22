package service

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/shared"
)

func TestFileOwner(t *testing.T) {
	t.Parallel()

	contactID := uuid.MustParse("0199a8f2-6a1e-7c3b-9d4e-2f5a6b7c8d9e")

	tests := []struct {
		name string
		from shared.Peer
		want string
	}{
		{
			name: "contact without identity",
			from: shared.Peer{ID: contactID, Type: shared.PeerContact},
			want: contactID.String(),
		},
		{
			name: "contact without gate",
			from: shared.Peer{ID: contactID, Type: shared.PeerContact, Identity: &shared.Identity{Issuer: "portal"}},
			want: contactID.String(),
		},
		{
			name: "empty gate id",
			from: shared.Peer{ID: contactID, Type: shared.PeerContact, Identity: &shared.Identity{ViaInfo: &shared.ViaInfo{}}},
			want: contactID.String(),
		},
		{
			name: "provider gate",
			from: shared.Peer{ID: contactID, Type: shared.PeerContact, Identity: &shared.Identity{ViaInfo: &shared.ViaInfo{ID: "gate-1"}}},
			want: "gate-1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tt.want, fileOwner(tt.from))
		})
	}
}
