package shared

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIdentity_DisplayNameFor(t *testing.T) {
	operator := &Identity{Issuer: IssuerWebitel, Name: "John Smith", ChatName: "Support"}
	operatorNoChatName := &Identity{Issuer: IssuerWebitel, Name: "John Smith"}
	otherOperator := &Identity{Issuer: IssuerWebitel, Name: "Jane Doe"}
	customer := &Identity{Issuer: "telegram", Name: "Customer", ChatName: "ignored"}

	tests := []struct {
		name    string
		subject *Identity
		viewer  *Identity
		want    string
	}{
		{name: "external viewer sees operator chat name", subject: operator, viewer: customer, want: "Support"},
		{name: "external viewer falls back to real name", subject: operatorNoChatName, viewer: customer, want: "John Smith"},
		{name: "internal viewer sees real name", subject: operator, viewer: otherOperator, want: "John Smith"},
		{name: "nil viewer sees real name", subject: operator, viewer: nil, want: "John Smith"},
		{name: "external contact chat name is never used", subject: customer, viewer: operator, want: "Customer"},
		{name: "nil subject", subject: nil, viewer: customer, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.subject.DisplayNameFor(tt.viewer))
		})
	}
}
