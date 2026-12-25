package domain

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"
)

// RoamingTrack selects the protocol-specific cross-AP roaming strategy.
type RoamingTrack string

const (
	RoamingTrackBLE     RoamingTrack = "ble_identity_clone"
	RoamingTrackClassic RoamingTrack = "classic_multi_pair"
)

// RoamingIdentityMode describes the BLE cluster address negotiation policy.
type RoamingIdentityMode string

const (
	RoamingModeAuto          RoamingIdentityMode = "auto"
	RoamingModeStaticRandom  RoamingIdentityMode = "static_random_optimal"
	RoamingModeAnchorPublic  RoamingIdentityMode = "anchor_public_clone"
)

// RoamingDeviceState describes the RF connectivity state of a cluster-owned roaming device.
type RoamingDeviceState string

const (
	RoamingStateConnected    RoamingDeviceState = "CONNECTED"
	RoamingStateStandby      RoamingDeviceState = "STANDBY"
	RoamingStateHandingOver  RoamingDeviceState = "HANDING_OVER"
	RoamingStateDisconnected RoamingDeviceState = "DISCONNECTED"
)

// RoamingAPRole describes an AP node's role for a specific roaming device.
type RoamingAPRole string

const (
	RoamingAPActive  RoamingAPRole = "ACTIVE"
	RoamingAPStandby RoamingAPRole = "STANDBY"
	RoamingAPReady   RoamingAPRole = "READY"
	RoamingAPBlocked RoamingAPRole = "BLOCKED"
	RoamingAPOffline RoamingAPRole = "OFFLINE"
)

// BLEPolicy configures Track A (BLE identity clone) cluster behavior and hysteresis.
type BLEPolicy struct {
	Mode                 RoamingIdentityMode `json:"mode"`
	ResolvedMode         RoamingIdentityMode `json:"resolved_mode"`
	ClusterBLEAddr       string              `json:"cluster_ble_addr"`
	AddrType             string              `json:"addr_type"` // "random" | "public"
	AnchorNodeID         string              `json:"anchor_node_id,omitempty"`
	RSSIDropThresholdDBm int32               `json:"rssi_drop_threshold_dbm"`
	DropHoldSeconds      int                 `json:"drop_hold_seconds"`
	BidWindowMS          int                 `json:"bid_window_ms"`
	BlockCooldownSeconds int                 `json:"block_cooldown_seconds"`
	RoamCooldownSeconds  int                 `json:"roam_cooldown_seconds"`
	GattProbeEnabled     *bool               `json:"gatt_probe_enabled,omitempty"`
	GattProbeIntervalMS  int                 `json:"gatt_probe_interval_ms,omitempty"`
	GattProbeIdleWindowS *int                `json:"gatt_probe_idle_window_s,omitempty"`
}

// EffectiveGattProbePolicy returns normalized Windows GATT probe settings
// (default: enabled, 2500ms interval, 180s active window after last input; 0 = always probe).
func (p BLEPolicy) EffectiveGattProbePolicy() (enabled bool, intervalMS int, idleWindowS int) {
	enabled = true
	if p.GattProbeEnabled != nil {
		enabled = *p.GattProbeEnabled
	}
	intervalMS = p.GattProbeIntervalMS
	if intervalMS <= 0 {
		intervalMS = 2500
	} else if intervalMS < 500 {
		intervalMS = 500
	} else if intervalMS > 60000 {
		intervalMS = 60000
	}
	idleWindowS = 180
	if p.GattProbeIdleWindowS != nil {
		if *p.GattProbeIdleWindowS < 0 {
			idleWindowS = 180
		} else {
			idleWindowS = *p.GattProbeIdleWindowS
		}
	}
	return enabled, intervalMS, idleWindowS
}

// ClassicBTPolicy configures Track B (Classic BT multi-pair) sensing and conservative hysteresis.
type ClassicBTPolicy struct {
	PreferMultipointStandby bool  `json:"prefer_multipoint_standby"`
	UseBLERSSISniffing      bool  `json:"use_ble_rssi_sniffing"`
	RSSISafeFloorDBm        int32 `json:"rssi_safe_floor_dbm"`
	HysteresisMarginDB      int32 `json:"hysteresis_margin_db"`
	TriggerHoldSeconds      int   `json:"trigger_hold_seconds"`
	BlockCooldownSeconds    int   `json:"block_cooldown_seconds"`
	RoamCooldownSeconds     int   `json:"roam_cooldown_seconds"`
}

// RoamingClusterConfig is the top-level persisted roaming policy in antportd.
type RoamingClusterConfig struct {
	BLEPolicy       BLEPolicy           `json:"ble_policy"`
	ClassicBTPolicy ClassicBTPolicy     `json:"classic_bt_policy"`
	RoomTopology    map[string][]string `json:"room_topology"`
}

// DefaultRoamingClusterConfig builds recommended defaults aligned with bluetooth_roaming_design.md.
func DefaultRoamingClusterConfig() RoamingClusterConfig {
	defaultProbeOn := true
	defaultIdleWindowS := 180
	return RoamingClusterConfig{
		BLEPolicy: BLEPolicy{
			Mode:                 RoamingModeAuto,
			ResolvedMode:         RoamingModeStaticRandom,
			ClusterBLEAddr:       GenerateStaticRandomMAC(),
			AddrType:             "random",
			RSSIDropThresholdDBm: -78,
			DropHoldSeconds:      3,
			BidWindowMS:          100,
			BlockCooldownSeconds: 8,
			RoamCooldownSeconds:  15,
			GattProbeEnabled:     &defaultProbeOn,
			GattProbeIntervalMS:  2500,
			GattProbeIdleWindowS: &defaultIdleWindowS,
		},
		ClassicBTPolicy: ClassicBTPolicy{
			PreferMultipointStandby: true,
			UseBLERSSISniffing:      true,
			RSSISafeFloorDBm:        -72,
			HysteresisMarginDB:      12,
			TriggerHoldSeconds:      5,
			BlockCooldownSeconds:    10,
			RoamCooldownSeconds:     20,
		},
		RoomTopology: make(map[string][]string),
	}
}

// BTAdapterCapability describes a host's Bluetooth controller identity and runtime
// address-modification capabilities probed via native OS APIs (zero external helper processes).
type BTAdapterCapability struct {
	Available          bool      `json:"available"`
	ControllerIndex    uint16    `json:"controller_index"`
	ControllerName     string    `json:"controller_name,omitempty"`
	NativeBDAddr       string    `json:"native_bd_addr,omitempty"`
	ActiveBDAddr       string    `json:"active_bd_addr,omitempty"`
	ActiveAddrType     string    `json:"active_addr_type,omitempty"` // "public" | "random"
	Powered            bool      `json:"powered"`
	LESupported        bool      `json:"le_supported"`
	LEEnabled          bool      `json:"le_enabled"`
	CanSetStaticAddr   bool      `json:"can_set_static_addr"`
	CanSetPublicAddr   bool      `json:"can_set_public_addr"`
	PublicAddrMethod   string    `json:"public_addr_method,omitempty"` // "native" | "vhci_proxy"
	ProxyAvailable     bool      `json:"proxy_available,omitempty"`
	ProxyActive        bool      `json:"proxy_active,omitempty"`
	PhysicalIndex      uint16    `json:"physical_index,omitempty"`
	VirtualIndex       uint16    `json:"virtual_index,omitempty"`
	VendorOpcode       string    `json:"vendor_opcode,omitempty"`
	SupportedSettings  uint32    `json:"supported_settings,omitempty"`
	CurrentSettings    uint32    `json:"current_settings,omitempty"`
	SupportedOptions   uint32    `json:"supported_options,omitempty"`
	MissingOptions     uint32    `json:"missing_options,omitempty"`
	Manufacturer       uint16    `json:"manufacturer,omitempty"`
	BluetoothVersion   uint8     `json:"bluetooth_version,omitempty"`
	Reason             string    `json:"reason,omitempty"`
	LastIdentityStatus string    `json:"last_identity_status,omitempty"` // "" | "APPLYING" | "OK" | "FAILED"
	LastIdentityError  string    `json:"last_identity_error,omitempty"`
	UpdatedAt          time.Time `json:"updated_at,omitempty"`
}

// BondingState holds the serialized BLE cryptographic context synced across Track A AP nodes.
type BondingState struct {
	DeviceMAC      string `json:"device_mac"`
	ClusterMAC     string `json:"cluster_mac"`
	AddressType    string `json:"address_type"` // "public" | "random"
	LTKHex         string `json:"ltk_hex,omitempty"`
	ERand          uint64 `json:"erand,omitempty"`
	EDIV           uint16 `json:"ediv,omitempty"`
	KeySize        uint8  `json:"key_size,omitempty"`
	Authenticated  bool   `json:"authenticated,omitempty"`
	IRKHex         string `json:"irk_hex,omitempty"`
	BlueZInfo      string `json:"bluez_info,omitempty"`
	GATTCache      []byte `json:"gatt_cache,omitempty"`
	GATTCacheVer   int    `json:"gatt_cache_ver,omitempty"`
}

// IsValidStaticRandomMAC checks BLE Static Random Address rules: 6 octets, top two bits == 11
// (first hex nibble in C/D/E/F), and lower 46 bits neither all 0 nor all 1.
func IsValidStaticRandomMAC(mac string) bool {
	b, ok := parseMACBytes(mac)
	if !ok {
		return false
	}
	if (b[0] & 0xC0) != 0xC0 {
		return false
	}
	allZero := (b[0]&0x3F) == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 && b[4] == 0 && b[5] == 0
	allOne := (b[0]&0x3F) == 0x3F && b[1] == 0xFF && b[2] == 0xFF && b[3] == 0xFF && b[4] == 0xFF && b[5] == 0xFF
	return !allZero && !allOne
}

// IsValidPublicMAC checks that mac is a valid non-zero, non-broadcast 6-octet BD_ADDR.
func IsValidPublicMAC(mac string) bool {
	b, ok := parseMACBytes(mac)
	if !ok {
		return false
	}
	allZero := b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 && b[4] == 0 && b[5] == 0
	allOne := b[0] == 0xFF && b[1] == 0xFF && b[2] == 0xFF && b[3] == 0xFF && b[4] == 0xFF && b[5] == 0xFF
	return !allZero && !allOne
}

func parseMACBytes(mac string) ([6]byte, bool) {
	var out [6]byte
	norm := NormalizeMAC(mac)
	parts := strings.Split(norm, ":")
	if len(parts) != 6 {
		return out, false
	}
	for i, p := range parts {
		if len(p) != 2 {
			return out, false
		}
		var v uint8
		if _, err := fmt.Sscanf(p, "%02X", &v); err != nil {
			return out, false
		}
		out[i] = v
	}
	return out, true
}

// GenerateStaticRandomMAC returns a valid 48-bit BLE Static Random Address (MSBs == 11,
// first nibble in C/D/E/F, lower 46 bits neither all 0 nor all 1).
func GenerateStaticRandomMAC() string {
	var b [6]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			b = [6]byte{0xC2, 0x4A, 0x7E, 0x91, 0x3B, 0x05}
			break
		}
		b[0] = (b[0] & 0x3F) | 0xC0
		allZero := (b[0]&0x3F) == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 && b[4] == 0 && b[5] == 0
		allOne := (b[0]&0x3F) == 0x3F && b[1] == 0xFF && b[2] == 0xFF && b[3] == 0xFF && b[4] == 0xFF && b[5] == 0xFF
		if !allZero && !allOne {
			break
		}
	}
	return fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", b[0], b[1], b[2], b[3], b[4], b[5])
}

// NormalizeMAC standardizes MAC strings (uppercase, colon-separated) across Linux/Windows/macOS.
func NormalizeMAC(mac string) string {
	s := strings.ToUpper(strings.TrimSpace(mac))
	s = strings.ReplaceAll(s, "-", ":")
	if !strings.Contains(s, ":") && len(s) == 12 {
		return fmt.Sprintf("%s:%s:%s:%s:%s:%s", s[0:2], s[2:4], s[4:6], s[6:8], s[8:10], s[10:12])
	}
	return s
}

// RoamingDeviceIDForMAC produces a deterministic cluster-wide identifier for a roaming MAC.
func RoamingDeviceIDForMAC(mac string) string {
	hex := strings.ToLower(strings.ReplaceAll(NormalizeMAC(mac), ":", ""))
	if hex == "" {
		return "roam_unknown"
	}
	return "roam_" + hex
}

// RoamingAPState tracks one AP node's eligibility, role, and signal strength for a roaming device.
type RoamingAPState struct {
	NodeID          string        `json:"node_id"`
	NodeName        string        `json:"node_name"`
	OSType          OSType        `json:"os_type,omitempty"`
	LocationTag     string        `json:"location_tag,omitempty"`
	Role            RoamingAPRole `json:"role"`
	Online          bool          `json:"online"`
	RssiDBm         int32         `json:"rssi_dbm,omitempty"`
	FilteredRssiDBm int32         `json:"filtered_rssi_dbm,omitempty"`
	HasRSSI         bool          `json:"has_rssi,omitempty"`
	GattRTTMS       float64       `json:"gatt_rtt_ms,omitempty"`
	GattLossPct     float64       `json:"gatt_loss_pct,omitempty"`
	GattProbeCount  int           `json:"gatt_probe_count,omitempty"`
	HasGattQuality  bool          `json:"has_gatt_quality,omitempty"`
	GattProbePaused bool          `json:"gatt_probe_paused,omitempty"`
	KeySynced       bool          `json:"key_synced"`
	Paired          bool          `json:"paired"`
	EndpointID      string        `json:"endpoint_id,omitempty"`
	LastSeenAt      *time.Time    `json:"last_seen_at,omitempty"`
}

// RoamingConsumerBinding describes a terminal currently consuming a cluster-owned roaming device.
// RouteID == 0 indicates either local consumption on the active AP host ("LOCAL") or a simulated binding ("SIMULATED").
type RoamingConsumerBinding struct {
	RouteID          uint32          `json:"route_id"`
	Epoch            uint16          `json:"epoch"`
	ConsumerNodeID   string          `json:"consumer_node_id"`
	ConsumerNodeName string          `json:"consumer_node_name"`
	ConsumerOS       OSType          `json:"consumer_os"`
	ShareMode        ShareMode       `json:"share_mode"`
	ModifierProfile  ModifierProfile `json:"modifier_profile"`
	Status           string          `json:"status"` // "PENDING" | "ACTIVE" | "SWITCHING" | "SUSPENDED" | "LOCAL" | "SIMULATED"
	PeerRTTUS        int32           `json:"peer_rtt_us,omitempty"`
}

// RoamingCapabilities summarizes RF capabilities relevant to Track B sensing priority.
type RoamingCapabilities struct {
	Multipoint     bool `json:"multipoint"`
	DualModeBLEAdv bool `json:"dual_mode_ble_adv"`
}

// BLEBondingStateRef exposes non-secret metadata references for Track A synced bonding state.
type BLEBondingStateRef struct {
	AddrType         string `json:"addr_type"`
	LTKEncryptedRef  string `json:"ltk_encrypted_ref,omitempty"`
	IRKEncryptedRef  string `json:"irk_encrypted_ref,omitempty"`
	GATTCacheVersion int    `json:"gatt_cache_version"`
}

// RoamingDevice is a first-class, cluster-owned peripheral decoupled from any single AgentNode.
// Its RF ingress plane (SupportedAPs / ActiveAPNodeID) and consumer plane (ConsumerBindings)
// evolve independently.
type RoamingDevice struct {
	DeviceID          string                   `json:"device_id"`
	IDSource          string                   `json:"id_source,omitempty"` // "serial" | "pnp" | "mac"
	ModelKey          string                   `json:"model_key,omitempty"`
	VendorID          string                   `json:"vendor_id,omitempty"`
	ProductID         string                   `json:"product_id,omitempty"`
	SerialNumber      string                   `json:"serial_number,omitempty"`
	DeviceMAC         string                   `json:"device_mac"`
	KnownMACs         []string                 `json:"known_macs,omitempty"`
	Name              string                   `json:"name"`
	Category         string                   `json:"category"` // "keyboard" | "mouse" | "combo" | "hid" | "headphone" | "speaker" | "headset" | "microphone" | "audio"
	MediaType        MediaType                `json:"media_type"`
	RoamingTrack     RoamingTrack             `json:"roaming_track"`
	State            RoamingDeviceState       `json:"state"`
	ActiveAPNodeID   string                   `json:"active_ap_node_id"`
	StandbyAPNodeID  string                   `json:"standby_ap_node_id,omitempty"`
	SupportedAPs     []RoamingAPState         `json:"supported_aps"`
	ConsumerBindings []RoamingConsumerBinding `json:"consumer_bindings"`
	Capabilities     RoamingCapabilities      `json:"capabilities"`
	BLEBondingState   *BLEBondingStateRef      `json:"ble_bonding_state,omitempty"`
	BondingSyncStatus string                   `json:"bonding_sync_status,omitempty"` // "" | "SYNCING" | "SYNCED" | "PARTIAL" | "FAILED"
	BondingSyncError  string                   `json:"bonding_sync_error,omitempty"`
	PendingAPNodeID   string                   `json:"pending_ap_node_id,omitempty"`
	HandoverHint     string                   `json:"handover_hint,omitempty"`
	Simulated        bool                     `json:"simulated,omitempty"`
	LastHandoverAt   *time.Time               `json:"last_handover_at,omitempty"`
	UpdatedAt        time.Time                `json:"updated_at"`
}

// Clone deep-copies slice and pointer fields of RoamingDevice.
func (d RoamingDevice) Clone() RoamingDevice {
	if d.SupportedAPs != nil {
		aps := make([]RoamingAPState, len(d.SupportedAPs))
		for i, ap := range d.SupportedAPs {
			if ap.LastSeenAt != nil {
				t := *ap.LastSeenAt
				ap.LastSeenAt = &t
			}
			aps[i] = ap
		}
		d.SupportedAPs = aps
	}
	if d.ConsumerBindings != nil {
		bs := make([]RoamingConsumerBinding, len(d.ConsumerBindings))
		copy(bs, d.ConsumerBindings)
		d.ConsumerBindings = bs
	}
	if d.BLEBondingState != nil {
		st := *d.BLEBondingState
		d.BLEBondingState = &st
	}
	if d.LastHandoverAt != nil {
		t := *d.LastHandoverAt
		d.LastHandoverAt = &t
	}
	if d.KnownMACs != nil {
		km := make([]string, len(d.KnownMACs))
		copy(km, d.KnownMACs)
		d.KnownMACs = km
	}
	return d
}
