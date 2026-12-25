export type OSType = 'linux' | 'windows' | 'darwin'
export type NodeStatus = 'ONLINE' | 'OFFLINE'
export type LogicalRole = 'WORKER' | 'CLIENT'
export type MediaType = 'HID' | 'AUDIO' | 'VIDEO' | 'GATT'
export type Direction = 'SOURCE' | 'SINK'
export type RouteStatus = 'PENDING' | 'ACTIVE' | 'SWITCHING' | 'SUSPENDED'
export type ShareMode = 'EXCLUSIVE' | 'MIRROR'
export type ModifierProfile = 'RAW' | 'MAC_SWAP_CMD_CTRL'

export type RoamingTrack = 'ble_identity_clone' | 'classic_multi_pair'
export type RoamingIdentityMode = 'auto' | 'static_random_optimal' | 'anchor_public_clone'
export type RoamingDeviceState = 'CONNECTED' | 'STANDBY' | 'HANDING_OVER' | 'DISCONNECTED'
export type RoamingAPRole = 'ACTIVE' | 'STANDBY' | 'READY' | 'BLOCKED' | 'OFFLINE'

export interface BTDeviceDTO {
  mac: string
  name: string
  class_of_device?: number
  category: 'keyboard' | 'mouse' | 'combo' | 'hid' | 'audio' | 'ble' | 'other'
  connected: boolean
  paired: boolean
  hid_path?: string
  endpoint_id?: string
}

export interface EndpointDTO {
  endpoint_id: string
  node_id: string
  device_id: string
  name: string
  logical_role: LogicalRole
  media_type: MediaType
  direction: Direction
  transport: string
  state: 'IDLE' | 'ACTIVE' | 'UNAVAILABLE'
  metadata?: Record<string, string>
}

export type AudioTransport = 'BLUETOOTH' | 'USB' | 'SPDIF' | 'HDMI' | 'ANALOG' | 'VIRTUAL'

export interface AudioDeviceDTO {
  device_id: string
  name: string
  role: 'render' | 'capture'
  category: 'speaker' | 'headphone' | 'microphone' | 'headset'
  transport: AudioTransport
  is_default?: boolean
  connected: boolean
  sample_rate?: number
  channels?: number
  endpoint_id?: string
  system_path?: string
}

export interface BTAdapterCapabilityDTO {
  available: boolean
  controller_index: number
  controller_name?: string
  native_bd_addr?: string
  active_bd_addr?: string
  active_addr_type?: 'public' | 'random'
  powered: boolean
  le_supported: boolean
  le_enabled: boolean
  can_set_static_addr: boolean
  can_set_public_addr: boolean
  public_addr_method?: 'native' | 'vhci_proxy'
  proxy_available?: boolean
  proxy_active?: boolean
  physical_index?: number
  virtual_index?: number
  vendor_opcode?: string
  supported_settings?: number
  current_settings?: number
  supported_options?: number
  missing_options?: number
  manufacturer?: number
  bluetooth_version?: number
  reason?: string
  last_identity_status?: '' | 'APPLYING' | 'OK' | 'FAILED'
  last_identity_error?: string
  updated_at?: string
}

export interface AgentNodeDTO {
  node_id: string
  name: string
  os_type: OSType
  location_tag: string
  data_plane_addrs: string[]
  cert_fingerprint: string
  status: NodeStatus
  ctrl_rtt_us: number
  last_seen_at: string
  endpoints: EndpointDTO[]
  bluetooth_devices?: BTDeviceDTO[]
  audio_devices?: AudioDeviceDTO[]
  bt_adapter?: BTAdapterCapabilityDTO
}

export interface IdentityCommandRequest {
  controller_index?: number
  addr: string
  addr_type: 'random' | 'public'
}

export interface ClusterIdentityResultDTO {
  cluster_addr: string
  addr_type: 'random' | 'public'
  dispatched: string[]
  skipped?: Record<string, string>
}

export interface RouteDTO {
  route_id: number
  epoch: number
  source_ref: string
  sink_ref: string
  media_type: MediaType
  forward_mode: 'DIRECT' | 'RELAY'
  share_mode: ShareMode
  modifier_profile: ModifierProfile
  status: RouteStatus
  peer_rtt_us?: number
  updated_at: string
}

export interface HotkeySlotDTO {
  slot: string
  hotkey: string
  source_endpoint_id: string
  target_endpoint_id: string
  modifier_profile: ModifierProfile
}

export interface EnrollmentTokenDTO {
  token: string
  expires_at: string
  hub_addr: string
}

export interface RoamingBLEPolicyDTO {
  mode: RoamingIdentityMode
  resolved_mode: RoamingIdentityMode
  cluster_ble_addr: string
  addr_type: 'random' | 'public'
  anchor_node_id?: string
  rssi_drop_threshold_dbm: number
  drop_hold_seconds: number
  bid_window_ms: number
  block_cooldown_seconds: number
  roam_cooldown_seconds: number
  gatt_probe_enabled?: boolean
  gatt_probe_interval_ms?: number
  gatt_probe_idle_window_s?: number
}

export interface RoamingClassicPolicyDTO {
  prefer_multipoint_standby: boolean
  use_ble_rssi_sniffing: boolean
  rssi_safe_floor_dbm: number
  hysteresis_margin_db: number
  trigger_hold_seconds: number
  block_cooldown_seconds: number
  roam_cooldown_seconds: number
}

export interface RoamingClusterConfigDTO {
  ble_policy: RoamingBLEPolicyDTO
  classic_bt_policy: RoamingClassicPolicyDTO
  room_topology: Record<string, string[]>
}

export interface RoamingAPStateDTO {
  node_id: string
  node_name: string
  os_type?: OSType
  location_tag?: string
  role: RoamingAPRole
  online: boolean
  rssi_dbm?: number
  filtered_rssi_dbm?: number
  has_rssi?: boolean
  gatt_rtt_ms?: number
  gatt_loss_pct?: number
  gatt_probe_count?: number
  has_gatt_quality?: boolean
  gatt_probe_paused?: boolean
  key_synced: boolean
  paired: boolean
  endpoint_id?: string
  last_seen_at?: string
}

export interface RoamingConsumerBindingDTO {
  route_id: number
  epoch: number
  consumer_node_id: string
  consumer_node_name: string
  consumer_os: OSType
  share_mode: ShareMode
  modifier_profile: ModifierProfile
  status: 'PENDING' | 'ACTIVE' | 'SWITCHING' | 'SUSPENDED' | 'LOCAL' | 'SIMULATED'
  peer_rtt_us?: number
}

export interface RoamingCapabilitiesDTO {
  multipoint: boolean
  dual_mode_ble_adv: boolean
}

export interface BLEBondingStateRefDTO {
  addr_type: string
  ltk_encrypted_ref?: string
  irk_encrypted_ref?: string
  gatt_cache_version: number
}

export interface RoamingDeviceDTO {
  device_id: string
  id_source?: 'serial' | 'pnp' | 'mac'
  model_key?: string
  vendor_id?: string
  product_id?: string
  serial_number?: string
  device_mac: string
  known_macs?: string[]
  name: string
  category: string
  media_type: MediaType
  roaming_track: RoamingTrack
  state: RoamingDeviceState
  active_ap_node_id: string
  standby_ap_node_id?: string
  supported_aps: RoamingAPStateDTO[]
  consumer_bindings: RoamingConsumerBindingDTO[]
  capabilities: RoamingCapabilitiesDTO
  ble_bonding_state?: BLEBondingStateRefDTO
  bonding_sync_status?: '' | 'SYNCING' | 'SYNCED' | 'PARTIAL' | 'FAILED'
  bonding_sync_error?: string
  pending_ap_node_id?: string
  handover_hint?: string
  simulated?: boolean
  last_handover_at?: string
  updated_at: string
}

export interface OnboardRoamingRequest {
  device_mac: string
  name: string
  category: string
  media_type?: MediaType
  track?: RoamingTrack
  ap_node_ids?: string[]
  active_ap_node_id?: string
  capabilities?: Partial<RoamingCapabilitiesDTO>
  simulated?: boolean
}

export interface AssignConsumerRequest {
  action?: 'assign' | 'remove' | 'release' | 'set_mode'
  consumer_node_id: string
  share_mode?: ShareMode
  modifier_profile?: ModifierProfile
}

export interface CreateRouteRequest {
  source_ref: string
  sink_ref?: string
  target_node_id?: string
  share_mode?: ShareMode
  modifier_profile?: ModifierProfile
}

export interface SwitchRouteRequest {
  source_endpoint_id: string
  target_sink_endpoint_id?: string
  target_node_id?: string
  share_mode?: ShareMode
  modifier_profile?: ModifierProfile
}

export interface RSSIObservationDTO {
  node_id: string
  device_mac: string
  rssi_dbm: number
  observed?: string
}

export interface ServerEvent<T = unknown> {
  type:
    | 'node.online'
    | 'node.offline'
    | 'endpoint.updated'
    | 'route.updated'
    | 'route.deleted'
    | 'metrics.rtt'
    | 'roaming.config.updated'
    | 'roaming.device.updated'
    | 'roaming.device.deleted'
    | 'roaming.handover.started'
    | 'roaming.handover.completed'
    | 'roaming.handover.fallback'
    | 'roaming.identity.dispatched'
    | 'roaming.identity.result'
    | 'roaming.rssi.tick'
  timestamp: string
  payload: T
}
