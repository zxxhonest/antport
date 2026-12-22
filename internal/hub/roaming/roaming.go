package roaming

import (
	"context"
	"time"

	"antport/internal/hub/domain"
	"antport/internal/hub/registry"
)

// RssiObservation captures a signal reading from a Bluetooth AP ant-agent.
type RssiObservation struct {
	NodeID    string    `json:"node_id"`
	DeviceMAC string    `json:"device_mac"`
	RssiDBm   int32     `json:"rssi_dbm"`
	Observed  time.Time `json:"observed,omitempty"`
}

// HandoverDecision represents a filtered, hysteresis-checked AP switch decision.
type HandoverDecision struct {
	DeviceID   string `json:"device_id"`
	DeviceMAC  string `json:"device_mac"`
	FromNodeID string `json:"from_node_id"`
	ToNodeID   string `json:"to_node_id"`
	Reason     string `json:"reason"`
}

// OnboardRequest registers a physical or simulated Bluetooth peripheral into the cluster-owned roaming pool.
type OnboardRequest struct {
	DeviceMAC      string                     `json:"device_mac"`
	Name           string                     `json:"name"`
	Category       string                     `json:"category"`
	MediaType      domain.MediaType           `json:"media_type,omitempty"`
	Track          domain.RoamingTrack        `json:"track,omitempty"`
	APNodeIDs      []string                   `json:"ap_node_ids,omitempty"`
	ActiveAPNodeID string                     `json:"active_ap_node_id,omitempty"`
	Capabilities   domain.RoamingCapabilities `json:"capabilities,omitempty"`
	Simulated      bool                       `json:"simulated,omitempty"`
}

// AssignConsumerRequest binds, switches, updates share mode, or releases consumer terminal(s)
// for a roaming device without modifying its underlying AP RF attachment.
type AssignConsumerRequest struct {
	Action          string                 `json:"action,omitempty"` // ""|"assign"|"remove"|"release"|"set_mode"
	ConsumerNodeID  string                 `json:"consumer_node_id"`
	ShareMode       domain.ShareMode       `json:"share_mode,omitempty"`
	ModifierProfile domain.ModifierProfile `json:"modifier_profile,omitempty"`
}

// EventSink publishes roaming state updates to WebSocket clients.
type EventSink func(eventType string, payload any)

// NodeRefreshSink asks the API/WS layer to re-emit a deduplicated node snapshot after
// a device enters or leaves the roaming pool.
type NodeRefreshSink func(nodeID string)

// Orchestrator manages the independent cluster-owned RoamingDevice pool, cluster identity
// policy, orthogonal consumer switching, and multi-AP roaming state transitions.
type Orchestrator interface {
	GetConfig() domain.RoamingClusterConfig
	UpdateConfig(ctx context.Context, cfg domain.RoamingClusterConfig) (domain.RoamingClusterConfig, error)

	ListDevices() []domain.RoamingDevice
	GetDevice(deviceID string) (domain.RoamingDevice, bool)
	RoamingMACSet() map[string]struct{}

	OnboardDevice(ctx context.Context, req OnboardRequest) (domain.RoamingDevice, error)
	AssignConsumer(ctx context.Context, deviceID string, req AssignConsumerRequest) (domain.RoamingDevice, error)
	HandoverDevice(ctx context.Context, deviceID string, targetAPNodeID string, reason string) (domain.RoamingDevice, error)
	RemoveDevice(ctx context.Context, deviceID string) error

	HandleRouteEvent(ctx context.Context, eventType string, rt domain.Route)
	HandleNodeEvent(ctx context.Context, evt registry.TopologyEvent)

	IngestRSSI(ctx context.Context, batch []RssiObservation) ([]HandoverDecision, error)
	SyncLinkKey(ctx context.Context, deviceMAC string, linkKey []byte) error
}
