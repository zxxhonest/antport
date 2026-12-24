import type {
  AgentNodeDTO,
  AssignConsumerRequest,
  ClusterIdentityResultDTO,
  CreateRouteRequest,
  EnrollmentTokenDTO,
  HotkeySlotDTO,
  IdentityCommandRequest,
  OnboardRoamingRequest,
  RoamingClusterConfigDTO,
  RoamingDeviceDTO,
  RouteDTO,
  RSSIObservationDTO,
  SwitchRouteRequest
} from './types'

const BASE_URL = '/api/v1'

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(`${BASE_URL}${path}`, {
    headers: { 'Content-Type': 'application/json', ...(init?.headers ?? {}) },
    ...init
  })
  if (!res.ok) {
    const body = await res.text()
    throw new Error(`HTTP ${res.status}: ${body || res.statusText}`)
  }
  if (res.status === 204) {
    return undefined as T
  }
  return (await res.json()) as T
}

export const antportApi = {
  listNodes: () => request<AgentNodeDTO[]>('/nodes'),
  getNode: (nodeId: string) => request<AgentNodeDTO>(`/nodes/${encodeURIComponent(nodeId)}`),
  deleteNode: (nodeId: string) =>
    request<void>(`/nodes/${encodeURIComponent(nodeId)}`, { method: 'DELETE' }),

  listRoutes: () => request<RouteDTO[]>('/routes'),
  createRoute: (req: CreateRouteRequest) =>
    request<RouteDTO>('/routes', { method: 'POST', body: JSON.stringify(req) }),
  deleteRoute: (routeId: number) =>
    request<void>(`/routes/${routeId}`, { method: 'DELETE' }),
  switchRoute: (req: SwitchRouteRequest) =>
    request<RouteDTO>('/routes/switch', { method: 'POST', body: JSON.stringify(req) }),

  listHotkeys: () => request<HotkeySlotDTO[]>('/hotkeys'),
  saveHotkeys: (slots: HotkeySlotDTO[]) =>
    request<HotkeySlotDTO[]>('/hotkeys', { method: 'PUT', body: JSON.stringify(slots) }),

  createEnrollmentToken: (ttlSeconds = 600) =>
    request<EnrollmentTokenDTO>('/tokens', {
      method: 'POST',
      body: JSON.stringify({ ttl_seconds: ttlSeconds })
    }),

  // Phase 3 Bluetooth roaming APIs
  getRoamingConfig: () => request<RoamingClusterConfigDTO>('/roaming/config'),
  saveRoamingConfig: (cfg: RoamingClusterConfigDTO) =>
    request<RoamingClusterConfigDTO>('/roaming/config', {
      method: 'PUT',
      body: JSON.stringify(cfg)
    }),
  listRoamingDevices: () => request<RoamingDeviceDTO[]>('/roaming/devices'),
  onboardRoamingDevice: (req: OnboardRoamingRequest) =>
    request<RoamingDeviceDTO>('/roaming/devices/onboard', {
      method: 'POST',
      body: JSON.stringify(req)
    }),
  assignRoamingConsumer: (deviceId: string, req: AssignConsumerRequest) =>
    request<RoamingDeviceDTO>(`/roaming/devices/${encodeURIComponent(deviceId)}/assign`, {
      method: 'POST',
      body: JSON.stringify(req)
    }),
  handoverRoamingDevice: (deviceId: string, targetApNodeId: string, reason = 'manual') =>
    request<RoamingDeviceDTO>(`/roaming/devices/${encodeURIComponent(deviceId)}/handover`, {
      method: 'POST',
      body: JSON.stringify({ target_ap_node_id: targetApNodeId, reason })
    }),
  deleteRoamingDevice: (deviceId: string) =>
    request<void>(`/roaming/devices/${encodeURIComponent(deviceId)}`, { method: 'DELETE' }),
  ingestRoamingRSSI: (observations: RSSIObservationDTO[]) =>
    request<{ ingested: number }>('/roaming/rssi', {
      method: 'POST',
      body: JSON.stringify(observations)
    }),

  // M3.2 Bluetooth adapter identity commands & AP cluster setup
  setNodeBTIdentity: (nodeId: string, req: IdentityCommandRequest) =>
    request<{ node_id: string; request_id: string; addr: string; addr_type: string; status: string }>(
      `/nodes/${encodeURIComponent(nodeId)}/bt-identity`,
      { method: 'POST', body: JSON.stringify(req) }
    ),
  applyClusterIdentity: (req: { node_ids?: string[]; addr?: string; addr_type?: 'random' | 'public' }) =>
    request<ClusterIdentityResultDTO>('/roaming/cluster/apply-identity', {
      method: 'POST',
      body: JSON.stringify(req)
    }),
  generateStaticAddr: () =>
    request<{ addr: string; addr_type: 'random' }>('/roaming/cluster/generate-static-addr', {
      method: 'POST'
    }),
  autoSyncRoamingBonding: (deviceId: string) =>
    request<{ status: string; device_id: string }>(
      `/roaming/devices/${encodeURIComponent(deviceId)}/auto-sync-bonding`,
      { method: 'POST' }
    ),
  pushCachedRoamingBonding: (deviceId: string) =>
    request<{ status: string; device_id: string }>(
      `/roaming/devices/${encodeURIComponent(deviceId)}/push-cached-bonding`,
      { method: 'POST' }
    ),
  syncRoamingBonding: (
    deviceId: string,
    state: {
      device_mac: string
      cluster_mac?: string
      address_type: 'random' | 'public'
      ltk_hex: string
      ediv?: number
      erand?: number
      key_size?: number
      authenticated?: boolean
      irk_hex?: string
    }
  ) =>
    request<{ status: string; device_id: string }>(
      `/roaming/devices/${encodeURIComponent(deviceId)}/bonding`,
      { method: 'POST', body: JSON.stringify(state) }
    )
}
