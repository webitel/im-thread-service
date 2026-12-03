package service

import (
	"reflect"
	"testing"

	"github.com/webitel/im-thread-service/gen/go/provider/v1"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
)

func TestMapEntitiesToProvider(t *testing.T) {
	t.Run("nil input yields nil", func(t *testing.T) {
		if got := mapEntitiesToProvider(nil); got != nil {
			t.Errorf("mapEntitiesToProvider(nil) = %v, want nil", got)
		}
	})

	t.Run("value-less entity leaves Value unset", func(t *testing.T) {
		got := mapEntitiesToProvider([]shared.Entity{{Type: "BOLD", Offset: 0, Length: 9}})

		want := []*provider.Entity{{Type: "BOLD", Offset: 0, Length: 9}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("mapEntitiesToProvider() = %v, want %v", got, want)
		}
	})

	t.Run("entity with value is carried over", func(t *testing.T) {
		got := mapEntitiesToProvider([]shared.Entity{{Type: "LINK", Offset: 4, Length: 22, Value: "https://example.com/x"}})

		if len(got) != 1 {
			t.Fatalf("expected 1 entity, got %v", got)
		}

		if got[0].GetValue() != "https://example.com/x" {
			t.Errorf("expected Value to carry over, got %v", got[0].Value)
		}
	})
}

func TestSenderName(t *testing.T) {
	msg := func(id *shared.Identity) *model.Message {
		return &model.Message{From: shared.Peer{Type: shared.PeerContact, Identity: id}}
	}

	tests := []struct {
		name string
		in   *model.Message
		want string
	}{
		{name: "nil message", in: nil, want: ""},
		{name: "no identity", in: msg(nil), want: ""},
		{name: "operator chat name", in: msg(&shared.Identity{Issuer: shared.IssuerWebitel, Name: "John Smith", ChatName: "Support"}), want: "Support"},
		{name: "operator without chat name falls back to real name", in: msg(&shared.Identity{Issuer: shared.IssuerWebitel, Name: "John Smith"}), want: "John Smith"},
		{name: "non-operator keeps chat name", in: msg(&shared.Identity{Issuer: "bot", Name: "Bot"}), want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := senderName(tt.in); got != tt.want {
				t.Errorf("senderName() = %q, want %q", got, tt.want)
			}
		})
	}
}
