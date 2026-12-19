package router

import (
	"context"

	"antport/internal/hub/domain"
)

// RouteCommand is pushed by Router via ControlPlane to target ant-agent sessions.
type RouteCommand struct {
	TargetNodeID    string
	Action          string // "START" | "STOP" | "HANDOVER"
	RouteID         uint32
	Epoch           uint16
	LocalEndpointID string
	MediaType       domain.MediaType
	LocalDirection  domain.Direction
	PeerNodeID      string
	PeerAddrs       []string
	PeerFingerprint string
	SessionToken    []byte
	ModifierProfile domain.ModifierProfile
}

// CommandDispatcher delivers signaling directives to connected Agents.
type CommandDispatcher interface {
	SendRouteCommand(ctx context.Context, cmd RouteCommand) error
	PushHotkeyConfig(ctx context.Context, nodeID string, escapeHotkey string, slots []domain.HotkeySlot) error
}

// CreateRouteInput requests a new directed A2A route.
type CreateRouteInput struct {
	SourceRef       string
	SinkRef         string
	ModifierProfile domain.ModifierProfile
}

// SwitchRouteInput atomically moves an active HID source to another sink (or empty/LOCAL to release).
type SwitchRouteInput struct {
	SourceEndpointID string
	TargetSinkID     string
	ModifierProfile  domain.ModifierProfile
}

// Coordinator manages the global Route matrix, Epoch sequencing, and A2A signaling.
type Coordinator interface {
	CreateRoute(ctx context.Context, in CreateRouteInput) (domain.Route, error)
	DeleteRoute(ctx context.Context, routeID uint32) error
	SwitchHIDTarget(ctx context.Context, in SwitchRouteInput) (*domain.Route, error)
	HandleHotkeySwitch(ctx context.Context, sourceNodeID, sourceEndpointID, slot string) (*domain.Route, error)
	HandleRouteAck(ctx context.Context, nodeID string, routeID uint32, epoch uint16, ok bool, activeAddr string, peerRTTUS int32, errMsg string)
	HandleNodeOffline(ctx context.Context, nodeID string) error
	// HandoverSource re-binds an active route to a new AP node (Phase 3 roaming).
	HandoverSource(ctx context.Context, routeID uint32, newSourceEndpointID string) (domain.Route, error)
	ListRoutes() []domain.Route
}
