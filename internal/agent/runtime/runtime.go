package runtime

import (
	"context"

	"antport/internal/hub/domain"
	"antport/internal/p2p"
)

// RouteDirective mirrors the control-plane route command delivered from antportd to ant-agent.
type RouteDirective struct {
	Action          string // "START" | "STOP" | "HANDOVER"
	RouteID         uint32
	Epoch           uint16
	LocalEndpointID string
	SourceDeviceID  string
	SourceHIDPath   string
	MediaType       domain.MediaType
	LocalDirection  domain.Direction
	ShareMode       domain.ShareMode
	Peer            p2p.PeerEndpoint
	SessionToken    []byte
	ModifierProfile domain.ModifierProfile
}

// ControlClient manages the persistent mTLS gRPC bidirectional stream to antportd.
type ControlClient interface {
	Connect(ctx context.Context, hubAddr string) error
	Register(ctx context.Context, node domain.AgentNode) error
	SyncEndpoints(ctx context.Context, fullReplace bool, upsert []domain.Endpoint, removeIDs []string) error
	SendHotkeySwitch(ctx context.Context, sourceEndpointID, slot string) error
	SendRouteAck(ctx context.Context, routeID uint32, epoch uint16, ok bool, activeAddr string, peerRTTUS int32, errMsg string) error
	Directives() <-chan RouteDirective
	Close() error
}

// Runtime orchestrates a unified ant-agent process hosting both logical Worker (Source)
// and logical Client (Sink) capabilities over direct Agent-to-Agent QUIC transport.
type Runtime interface {
	Start(ctx context.Context) error
	ApplyDirective(ctx context.Context, d RouteDirective) error
	LocalEndpoints() []domain.Endpoint
	Stop(ctx context.Context) error
}
