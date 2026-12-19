package domain

import "time"

type OSType string

const (
	OSLinux   OSType = "linux"
	OSWindows OSType = "windows"
	OSDarwin  OSType = "darwin"
)

type NodeStatus string

const (
	NodeOnline  NodeStatus = "ONLINE"
	NodeOffline NodeStatus = "OFFLINE"
)

type LogicalRole string

const (
	RoleWorker LogicalRole = "WORKER"
	RoleClient LogicalRole = "CLIENT"
)

type MediaType string

const (
	MediaHID   MediaType = "HID"
	MediaAudio MediaType = "AUDIO"
	MediaVideo MediaType = "VIDEO"
	MediaGATT  MediaType = "GATT"
)

type Direction string

const (
	DirectionSource Direction = "SOURCE"
	DirectionSink   Direction = "SINK"
)

type RouteStatus string

const (
	RoutePending   RouteStatus = "PENDING"
	RouteActive    RouteStatus = "ACTIVE"
	RouteSwitching RouteStatus = "SWITCHING"
	RouteSuspended RouteStatus = "SUSPENDED"
)

type ForwardMode string

const (
	ForwardDirect ForwardMode = "DIRECT"
	ForwardRelay  ForwardMode = "RELAY"
)

type ModifierProfile string

const (
	ModifierRaw            ModifierProfile = "RAW"
	ModifierMacSwapCmdCtrl ModifierProfile = "MAC_SWAP_CMD_CTRL"
)

// AgentNode represents a physical or virtual host running ant-agent.
type AgentNode struct {
	NodeID          string     `json:"node_id"`
	Name            string     `json:"name"`
	OSType          OSType     `json:"os_type"`
	LocationTag     string     `json:"location_tag"`
	DataPlaneAddrs  []string   `json:"data_plane_addrs"`
	CertFingerprint string     `json:"cert_fingerprint"`
	Status          NodeStatus `json:"status"`
	CtrlRTTUS       int32      `json:"ctrl_rtt_us"`
	LastSeenAt      time.Time  `json:"last_seen_at"`
	Endpoints       []Endpoint `json:"endpoints"`
}

// LogicalDevice anchors a physical peripheral across AP roaming transitions (Phase 3).
type LogicalDevice struct {
	DeviceID      string `json:"device_id"`
	DisplayName   string `json:"display_name"`
	ActiveNodeID  string `json:"active_node_id"`
	RoamingPolicy string `json:"roaming_policy"`
}

// Endpoint represents a standardized unidirectional capability exposed by an AgentNode.
type Endpoint struct {
	EndpointID  string            `json:"endpoint_id"`
	NodeID      string            `json:"node_id"`
	DeviceID    string            `json:"device_id"`
	Name        string            `json:"name"`
	LogicalRole LogicalRole       `json:"logical_role"`
	MediaType   MediaType         `json:"media_type"`
	Direction   Direction         `json:"direction"`
	Transport   string            `json:"transport"`
	State       string            `json:"state"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// Route represents a directed Source -> Sink mapping coordinated by antportd
// and executed directly Agent-to-Agent over QUIC.
type Route struct {
	RouteID         uint32          `json:"route_id"`
	Epoch           uint16          `json:"epoch"`
	SourceRef       string          `json:"source_ref"`
	SinkRef         string          `json:"sink_ref"`
	MediaType       MediaType       `json:"media_type"`
	ForwardMode     ForwardMode     `json:"forward_mode"`
	ModifierProfile ModifierProfile `json:"modifier_profile"`
	Status          RouteStatus     `json:"status"`
	PeerRTTUS       int32           `json:"peer_rtt_us,omitempty"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

// HotkeySlot binds a local switch hotkey on a source node to a target sink endpoint.
type HotkeySlot struct {
	Slot             string          `json:"slot"`
	Hotkey           string          `json:"hotkey"`
	SourceEndpointID string          `json:"source_endpoint_id"`
	TargetEndpointID string          `json:"target_endpoint_id"`
	ModifierProfile  ModifierProfile `json:"modifier_profile"`
}
