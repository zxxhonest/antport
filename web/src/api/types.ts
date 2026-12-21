export type OSType = 'linux' | 'windows' | 'darwin'
export type NodeStatus = 'ONLINE' | 'OFFLINE'
export type LogicalRole = 'WORKER' | 'CLIENT'
export type MediaType = 'HID' | 'AUDIO' | 'VIDEO' | 'GATT'
export type Direction = 'SOURCE' | 'SINK'
export type RouteStatus = 'PENDING' | 'ACTIVE' | 'SWITCHING' | 'SUSPENDED'
export type ShareMode = 'EXCLUSIVE' | 'MIRROR'
export type ModifierProfile = 'RAW' | 'MAC_SWAP_CMD_CTRL'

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

export interface ServerEvent<T = unknown> {
  type:
    | 'node.online'
    | 'node.offline'
    | 'endpoint.updated'
    | 'route.updated'
    | 'route.deleted'
    | 'metrics.rtt'
  timestamp: string
  payload: T
}
