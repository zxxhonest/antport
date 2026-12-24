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
	MsgRouteAck         = "ROUTE_ACK"
	MsgRSSIReport       = "RSSI_REPORT"
	MsgAPCapability     = "AP_CAPABILITY_REPORT"
	MsgAPIdentityResult = "AP_IDENTITY_RESULT"
	MsgRoamingRSSIBatch = "ROAMING_RSSI_BATCH"
	MsgRoamingBidReport = "ROAMING_BID_REPORT"
	MsgBondingUpload    = "BONDING_STATE_UPLOAD"
)

// HubCommand types sent from antportd to ant-agent.
const (
	CmdRegisterAck        = "REGISTER_ACK"
	CmdHeartbeatAck       = "HEARTBEAT_ACK"
	CmdRouteDirective     = "ROUTE_DIRECTIVE"
	CmdHotkeyConfig       = "HOTKEY_CONFIG"
	CmdClusterIdentitySet  = "CLUSTER_IDENTITY_SET"
	CmdBondingStateSync    = "BONDING_STATE_SYNC"
	CmdBondingStateRequest = "BONDING_STATE_REQUEST"
	CmdRoamingAPAction     = "ROAMING_AP_ACTION"
	CmdGattProbeConfig     = "GATT_PROBE_CONFIG"
)

// AgentMessage is the envelope sent by ant-agent over the mTLS control stream.
type AgentMessage struct {
	Type           string                   `json:"type"`
	Register       *RegisterAgentPayload    `json:"register,omitempty"`
	Heartbeat      *HeartbeatPayload        `json:"heartbeat,omitempty"`
	EndpointSync   *EndpointSyncPayload     `json:"endpoint_sync,omitempty"`
	HotkeySwitch   *HotkeySwitchPayload     `json:"hotkey_switch,omitempty"`
	RouteAck       *RouteAckPayload         `json:"route_ack,omitempty"`
	APCapability   *APCapabilityPayload     `json:"ap_capability,omitempty"`
	IdentityResult *APIdentityResultPayload `json:"identity_result,omitempty"`
	RSSIBatch      *RoamingRSSIBatchPayload `json:"rssi_batch,omitempty"`
	BidReport      *RoamingBidReportPayload `json:"bid_report,omitempty"`
	BondingUpload  *BondingStatePayload     `json:"bonding_upload,omitempty"`
}

type RegisterAgentPayload struct {
	NodeID           string                      `json:"node_id"`
	Name             string                      `json:"name"`
	OSType           domain.OSType               `json:"os_type"`
	LocationTag      string                      `json:"location_tag"`
	DataPlaneAddrs   []string                    `json:"data_plane_addrs"`
	CertFingerprint  string                      `json:"cert_fingerprint"`
	Endpoints        []domain.Endpoint           `json:"endpoints"`
	BluetoothDevices []domain.BTDeviceInfo       `json:"bluetooth_devices,omitempty"`
	AudioDevices     []domain.AudioDeviceInfo    `json:"audio_devices,omitempty"`
	BTAdapter        *domain.BTAdapterCapability `json:"bt_adapter,omitempty"`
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
	Type               string                      `json:"type"`
	RegisterAck        *RegisterAckPayload         `json:"register_ack,omitempty"`
	HeartbeatAck       *HeartbeatAckPayload        `json:"heartbeat_ack,omitempty"`
	RouteDirective     *RouteDirectivePayload      `json:"route_directive,omitempty"`
	HotkeyConfig       *HotkeyConfigPayload        `json:"hotkey_config,omitempty"`
	ClusterIdentitySet *ClusterIdentitySetPayload  `json:"cluster_identity_set,omitempty"`
	BondingStateSync   *BondingStatePayload        `json:"bonding_state_sync,omitempty"`
	BondingStateReq    *BondingStateRequestPayload `json:"bonding_state_req,omitempty"`
	RoamingAPAction    *RoamingAPActionPayload     `json:"roaming_ap_action,omitempty"`
	GattProbeConfig    *GattProbeConfigPayload     `json:"gatt_probe_config,omitempty"`
}

// GattProbeConfigPayload configures Windows GATT link-quality probing to preserve peripheral sleep.
type GattProbeConfigPayload struct {
	Enabled     bool `json:"enabled"`
	IntervalMS  int  `json:"interval_ms"`
	IdleWindowS int  `json:"idle_window_s"` // 0 = always probe; >0 = only probe within N seconds of last input
}

// APCapabilityPayload reports the host's Bluetooth controller identity & modification capabilities.
type APCapabilityPayload struct {
	Adapter domain.BTAdapterCapability `json:"adapter"`
}

// APIdentityResultPayload reports the outcome of a CLUSTER_IDENTITY_SET command.
type APIdentityResultPayload struct {
	RequestID  string                     `json:"request_id,omitempty"`
	OK         bool                       `json:"ok"`
	TargetAddr string                     `json:"target_addr"`
	AddrType   string                     `json:"addr_type"` // "random" | "public"
	Error      string                     `json:"error,omitempty"`
	Adapter    domain.BTAdapterCapability `json:"adapter"`
}

// ClusterIdentitySetPayload instructs an ant-agent to apply a Static Random or Public Bluetooth address.
type ClusterIdentitySetPayload struct {
	RequestID       string `json:"request_id,omitempty"`
	ControllerIndex uint16 `json:"controller_index,omitempty"`
	Addr            string `json:"addr"`
	AddrType        string `json:"addr_type"` // "random" | "public"
	Persist         bool   `json:"persist,omitempty"`
}

// RoamingRSSIItem carries one RSSI or Windows GATT link-quality measurement for a roaming peripheral.
type RoamingRSSIItem struct {
	DeviceMAC      string  `json:"device_mac"`
	RssiDBm        int32   `json:"rssi_dbm,omitempty"`
	HasRSSI        bool    `json:"has_rssi,omitempty"`
	GattRTTMS      float64 `json:"gatt_rtt_ms,omitempty"`
	GattLossPct    float64 `json:"gatt_loss_pct,omitempty"`
	GattProbeCount  int     `json:"gatt_probe_count,omitempty"`
	HasGattQuality  bool    `json:"has_gatt_quality,omitempty"`
	GattProbePaused bool    `json:"gatt_probe_paused,omitempty"`
	ObservedUnixMS  int64   `json:"observed_unix_ms,omitempty"`
	Source         string  `json:"source,omitempty"` // "hci_read_rssi" | "le_adv" | "win_gatt_probe"
}

type RoamingRSSIBatchPayload struct {
	Items []RoamingRSSIItem `json:"items"`
}

type RoamingBidReportPayload struct {
	DeviceID       string `json:"device_id"`
	DeviceMAC      string `json:"device_mac"`
	AddrType       string `json:"addr_type,omitempty"`
	RssiDBm        int32  `json:"rssi_dbm"`
	ObservedUnixMS int64  `json:"observed_unix_ms"`
}

type BondingStatePayload struct {
	DeviceID string              `json:"device_id"`
	State    domain.BondingState `json:"state"`
	Error    string              `json:"error,omitempty"`
}

// BondingStateRequestPayload asks an AP that currently holds a paired device to read
// its OS pairing context and upload it via BONDING_STATE_UPLOAD for cluster-wide sync.
type BondingStateRequestPayload struct {
	DeviceID   string `json:"device_id"`
	DeviceMAC  string `json:"device_mac"`
	ClusterMAC string `json:"cluster_mac,omitempty"`
}

// RoamingAPActionPayload commands an AP during the Track A 5-step BLE handover state machine.
type RoamingAPActionPayload struct {
	Action           string `json:"action"` // "PREHEAT_SCAN" | "STOP_SCAN" | "DISCONNECT_AND_BLOCK" | "UNBLOCK" | "CONNECT_DEVICE"
	DeviceID         string `json:"device_id"`
	DeviceMAC        string `json:"device_mac"`
	AddrType         string `json:"addr_type,omitempty"` // "public" | "random"
	BlockSeconds     int    `json:"block_seconds,omitempty"`
	ScanDurationMS   int    `json:"scan_duration_ms,omitempty"`
	ConnIntervalMin  uint16 `json:"conn_interval_min,omitempty"` // 1.25ms units (6 = 7.5ms)
	ConnIntervalMax  uint16 `json:"conn_interval_max,omitempty"` // 1.25ms units (12 = 15ms)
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
