package mapper

import (
	"testing"

	"github.com/stretchr/testify/require"

	impb "github.com/webitel/im-thread-service/gen/go/thread/v1"
)

func TestMapPeerFromProto_MapsChatName(t *testing.T) {
	peer := MapPeerFromProto(&impb.Peer{
		Kind: &impb.Peer_ContactId{ContactId: "f3c43767-2d68-4df7-b6f8-cd57ec050dc1"},
		Identity: &impb.Identity{
			Issuer:   "webitel",
			Name:     "John Smith",
			ChatName: "Support",
		},
	})

	require.NotNil(t, peer.Identity)
	require.Equal(t, "webitel", peer.Identity.Issuer)
	require.Equal(t, "John Smith", peer.Identity.Name)
	require.Equal(t, "Support", peer.Identity.ChatName)
}
