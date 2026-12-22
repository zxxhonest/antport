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
	SourceDeviceID  string
	SourceHIDPath   string
	MediaType       domain.MediaType
	LocalDirection  domain.Direction
	ShareMode       domain.ShareMode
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

// CreateRouteInput requests a new directed A2A device attachment.
// Callers may specify TargetNodeID (preferred device-centric model) and leave SinkRef empty;
// the Coordinator automatically picks the matching local consumer endpoint for the device's MediaType.
type CreateRouteInput struct {
	SourceRef       string
	SinkRef         string
	TargetNodeID    string
	ShareMode       domain.ShareMode
	ModifierProfile domain.ModifierProfile
}

// SwitchRouteInput atomically moves an active HID source to another node/sink (or empty/LOCAL to release).
type SwitchRouteInput struct {
	SourceEndpointID string
	TargetSinkID     string
	TargetNodeID     string
	ShareMode        domain.ShareMode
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
	// HandoverSource re-binds an active route to a new source AP node (Phase 3 forward roaming).
	HandoverSource(ctx context.Context, routeID uint32, newSourceEndpointID string) (domain.Route, error)
	// HandoverSink re-binds an active reverse route (e.g., BT speaker/headphone) to a new sink AP node (Phase 3 reverse roaming).
	HandoverSink(ctx context.Context, routeID uint32, newSinkEndpointID string) (domain.Route, error)
	ListRoutes() []domain.Route
}
