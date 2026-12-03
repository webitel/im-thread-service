// Package model defines the core domain entities and business logic rules
// for the IM Thread service. This package is the heart of the application
// and must remain independent of any external frameworks or transport layers.
package shared

import (
	"cmp"
	"time"

	"github.com/google/uuid"
)

type PeerType int16

//go:generate stringer -type=PeerType
const (
	PeerContact PeerType = iota + 1
	PeerGroup
	PeerChannel
	PeerThread
)

// ViaInfo is the gate (im-providers) an identity came through.
type ViaInfo struct {
	// ID is the gate id.
	ID string
	// Name is the gate display name.
	Name string
	// Type is the provider type, e.g. facebook | whatsapp | telegram_bot.
	Type string
}

// IssuerWebitel is the issuer of internal Webitel users (operators). Any other
// issuer denotes an external contact.
const IssuerWebitel = "webitel"

type Identity struct {
	Issuer string
	// Name is the real name, shown everywhere inside Webitel.
	Name string
	// ChatName is the operator's chat display name (wbt_user.chat_name) shown to
	// external contacts instead of Name. Empty when the operator has none.
	ChatName string
	ViaInfo  *ViaInfo
}

// IsExternal reports whether the identity belongs to a contact outside Webitel.
func (i *Identity) IsExternal() bool {
	return i != nil && i.Issuer != IssuerWebitel
}

// DisplayNameFor returns the name of i as seen by viewer: an external viewer sees
// an operator's (iss=webitel) ChatName when it is set; everyone else sees Name.
func (i *Identity) DisplayNameFor(viewer *Identity) string {
	if i == nil {
		return ""
	}

	if i.Issuer == IssuerWebitel && viewer.IsExternal() {
		return cmp.Or(i.ChatName, i.Name)
	}

	return i.Name
}

type Peer struct {
	ID       uuid.UUID `json:"id" db:"id"`
	Type     PeerType  `json:"type" db:"type"`
	Identity *Identity `json:"identity"`
}

func (p Peer) ResolveContactID() *uuid.UUID {
	if p.Type != PeerContact {
		return nil
	}

	return &p.ID
}

func (p Peer) ResolveThreadID() *uuid.UUID {
	if p.Type != PeerThread {
		return nil
	}

	return &p.ID
}

// ResolveVia returns the gate id of the peer, or nil when it has none.
func (p Peer) ResolveVia() *string {
	identity := p.Identity
	if identity == nil || identity.ViaInfo == nil || identity.ViaInfo.ID == "" {
		return nil
	}

	gateID := identity.ViaInfo.ID

	return &gateID
}

func (p Peer) ResolveViaInfo() *ViaInfo {
	identity := p.Identity
	if identity == nil {
		return nil
	}

	return identity.ViaInfo
}

type BaseModel struct {
	ID        uuid.UUID `json:"id"`
	DomainID  int       `json:"domain_id"`
	CreatedBy int       `json:"created_by"`
	UpdatedBy int       `json:"updated_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (b *BaseModel) CreatedAtMilliseconds() int64 {
	return max(b.CreatedAt.UnixMilli(), 0)
}

func (b *BaseModel) UpdatedAtMilliseconds() int64 {
	return max(b.UpdatedAt.UnixMilli(), 0)
}

type Entity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	Value  string `json:"value,omitempty"`
}
