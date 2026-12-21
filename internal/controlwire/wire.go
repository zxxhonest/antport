package controlwire

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"

	"antport/internal/hub/domain"
)

// MaxFrameSize guards against oversized control frames (4 MiB).
const MaxFrameSize = 4 << 20

var ErrFrameTooLarge = errors.New("controlwire: frame exceeds max size")

// Connection preamble kinds.
const (
	ConnKindEnroll  = "ENROLL"
	ConnKindControl = "CONTROL"
)

// Preamble identifies whether a TLS connection on the hub control port is an
// enrollment request or an authenticated persistent control stream.
type Preamble struct {
	Kind string `json:"kind"`
}

// EnrollRequest is sent during first-time onboarding before mTLS certs exist.
type EnrollRequest struct {
	Token  string `json:"token"`
	NodeID string `json:"node_id"`
	Name   string `json:"name"`
	OSType string `json:"os_type"`
	CSRPEM []byte `json:"csr_pem"`
}

// EnrollResponse returns the hub-signed leaf certificate and Root CA certificate.
type EnrollResponse struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error,omitempty"`
	NodeID      string `json:"node_id,omitempty"`
	NodeCertPEM []byte `json:"node_cert_pem,omitempty"`
	CACertPEM   []byte `json:"ca_cert_pem,omitempty"`
}

// AgentMessage types sent from ant-agent to antportd.
const (
	MsgRegisterAgent = "REGISTER_AGENT"
	MsgHeartbeat     = "HEARTBEAT"
	MsgEndpointSync  = "ENDPOINT_SYNC"
	MsgHotkeySwitch  = "HOTKEY_SWITCH"
	MsgRouteAck      = "ROUTE_ACK"
	MsgRSSIReport    = "RSSI_REPORT"
)

// HubCommand types sent from antportd to ant-agent.
const (
	CmdRegisterAck    = "REGISTER_ACK"
	CmdHeartbeatAck   = "HEARTBEAT_ACK"
	CmdRouteDirective = "ROUTE_DIRECTIVE"
	CmdHotkeyConfig   = "HOTKEY_CONFIG"
)

// AgentMessage is the envelope sent by ant-agent over the mTLS control stream.
type AgentMessage struct {
	Type         string                `json:"type"`
	Register     *RegisterAgentPayload `json:"register,omitempty"`
	Heartbeat    *HeartbeatPayload     `json:"heartbeat,omitempty"`
	EndpointSync *EndpointSyncPayload  `json:"endpoint_sync,omitempty"`
	HotkeySwitch *HotkeySwitchPayload  `json:"hotkey_switch,omitempty"`
	RouteAck     *RouteAckPayload      `json:"route_ack,omitempty"`
}

type RegisterAgentPayload struct {
	NodeID           string                   `json:"node_id"`
	Name             string                   `json:"name"`
	OSType           domain.OSType            `json:"os_type"`
	LocationTag      string                   `json:"location_tag"`
	DataPlaneAddrs   []string                 `json:"data_plane_addrs"`
	CertFingerprint  string                   `json:"cert_fingerprint"`
	Endpoints        []domain.Endpoint        `json:"endpoints"`
	BluetoothDevices []domain.BTDeviceInfo    `json:"bluetooth_devices,omitempty"`
	AudioDevices     []domain.AudioDeviceInfo `json:"audio_devices,omitempty"`
}

type HeartbeatPayload struct {
	SentUnixUS     int64            `json:"sent_unix_us"`
	ActiveRoutes   int32            `json:"active_routes"`
	RoutePeerRTTUS map[uint32]int32 `json:"route_peer_rtt_us,omitempty"`
}

type EndpointSyncPayload struct {
	FullReplace      bool                     `json:"full_replace"`
	Upsert           []domain.Endpoint        `json:"upsert,omitempty"`
	RemoveIDs        []string                 `json:"remove_ids,omitempty"`
	BluetoothDevices []domain.BTDeviceInfo    `json:"bluetooth_devices,omitempty"`
	HasBTDevices     bool                     `json:"has_bt_devices,omitempty"`
	AudioDevices     []domain.AudioDeviceInfo `json:"audio_devices,omitempty"`
	HasAudioDevices  bool                     `json:"has_audio_devices,omitempty"`
}

type HotkeySwitchPayload struct {
	SourceEndpointID string `json:"source_endpoint_id"`
	TargetSlot       string `json:"target_slot"`
}

type RouteAckPayload struct {
	RouteID    uint32 `json:"route_id"`
	Epoch      uint16 `json:"epoch"`
	OK         bool   `json:"ok"`
	ErrorMsg   string `json:"error_msg,omitempty"`
	ActiveAddr string `json:"active_addr,omitempty"`
	PeerRTTUS  int32  `json:"peer_rtt_us,omitempty"`
}

// HubCommand is the envelope sent by antportd over the mTLS control stream.
type HubCommand struct {
	Type           string                 `json:"type"`
	RegisterAck    *RegisterAckPayload    `json:"register_ack,omitempty"`
	HeartbeatAck   *HeartbeatAckPayload   `json:"heartbeat_ack,omitempty"`
	RouteDirective *RouteDirectivePayload `json:"route_directive,omitempty"`
	HotkeyConfig   *HotkeyConfigPayload   `json:"hotkey_config,omitempty"`
}

type RegisterAckPayload struct {
	Accepted     bool   `json:"accepted"`
	RejectReason string `json:"reject_reason,omitempty"`
	HubUnixUS    int64  `json:"hub_unix_us"`
	HeartbeatMS  uint32 `json:"heartbeat_ms"`
}

type HeartbeatAckPayload struct {
	EchoSentUnixUS int64 `json:"echo_sent_unix_us"`
	HubRecvUnixUS  int64 `json:"hub_recv_unix_us"`
	HubSendUnixUS  int64 `json:"hub_send_unix_us"`
}

type RouteDirectivePayload struct {
	Action          string                 `json:"action"` // "START" | "STOP" | "HANDOVER"
	RouteID         uint32                 `json:"route_id"`
	Epoch           uint16                 `json:"epoch"`
	LocalEndpointID string                 `json:"local_endpoint_id"`
	SourceDeviceID  string                 `json:"source_device_id,omitempty"`
	SourceHIDPath   string                 `json:"source_hid_path,omitempty"`
	MediaType       domain.MediaType       `json:"media_type"`
	LocalDirection  domain.Direction       `json:"local_direction"`
	ShareMode       domain.ShareMode       `json:"share_mode"`
	PeerNodeID      string                 `json:"peer_node_id"`
	PeerAddrs       []string               `json:"peer_addrs"`
	PeerFingerprint string                 `json:"peer_cert_fingerprint"`
	SessionToken    []byte                 `json:"session_token"`
	ModifierProfile domain.ModifierProfile `json:"modifier_profile"`
}

type HotkeyConfigPayload struct {
	EscapeHotkey string              `json:"escape_hotkey"`
	Slots        []domain.HotkeySlot `json:"slots"`
}

// WriteJSON writes a 4-byte length-prefixed JSON frame to w.
func WriteJSON(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) > MaxFrameSize {
		return ErrFrameTooLarge
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// ReadJSON reads a 4-byte length-prefixed JSON frame from r into dst.
func ReadJSON(r io.Reader, dst any) error {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n > MaxFrameSize {
		return ErrFrameTooLarge
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	return json.Unmarshal(buf, dst)
}
