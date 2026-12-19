import type {
  AgentNodeDTO,
  CreateRouteRequest,
  EnrollmentTokenDTO,
  HotkeySlotDTO,
  RouteDTO,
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
    })
}
