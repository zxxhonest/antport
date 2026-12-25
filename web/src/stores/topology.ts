import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { antportApi } from '@/api/client'
import { AntPortEventClient } from '@/api/ws'
import type {
  AgentNodeDTO,
  HotkeySlotDTO,
  RoamingClusterConfigDTO,
  RoamingDeviceDTO,
  RouteDTO,
  ServerEvent
} from '@/api/types'

function normalizeMAC(mac: string): string {
  return mac.trim().replace(/-/g, ':').toUpperCase()
}

export const useTopologyStore = defineStore('topology', () => {
  const nodes = ref<AgentNodeDTO[]>([])
  const routes = ref<RouteDTO[]>([])
  const hotkeys = ref<HotkeySlotDTO[]>([])
  const roamingDevices = ref<RoamingDeviceDTO[]>([])
  const roamingConfig = ref<RoamingClusterConfigDTO | null>(null)
  const roamingHandoverNotice = ref<Record<string, string>>({})
  const loading = ref(false)
  const error = ref<string | null>(null)
  const wsConnected = ref(false)

  let wsClient: AntPortEventClient | null = null
  let unsubscribe: (() => void) | null = null
  let unsubStatus: (() => void) | null = null

  const onlineNodes = computed(() => nodes.value.filter((n) => n.status === 'ONLINE'))
  const activeRoutes = computed(() => routes.value.filter((r) => r.status === 'ACTIVE'))
  const sourceEndpoints = computed(() =>
    nodes.value.flatMap((n) =>
      (n.endpoints ?? [])
        .filter((e) => e.direction === 'SOURCE')
        .map((e) => ({ ...e, nodeName: n.name, osType: n.os_type, online: n.status === 'ONLINE' }))
    )
  )
  const sinkEndpoints = computed(() =>
    nodes.value.flatMap((n) =>
      (n.endpoints ?? [])
        .filter((e) => e.direction === 'SINK')
        .map((e) => ({ ...e, nodeName: n.name, osType: n.os_type, online: n.status === 'ONLINE' }))
    )
  )

  const roamingMACSet = computed(() => {
    const s = new Set<string>()
    for (const d of roamingDevices.value) {
      if (d.device_mac) s.add(normalizeMAC(d.device_mac))
    }
    return s
  })

  const roamingEndpointIDSet = computed(() => {
    const s = new Set<string>()
    for (const d of roamingDevices.value) {
      for (const ap of d.supported_aps ?? []) {
        if (ap.endpoint_id) s.add(ap.endpoint_id)
      }
    }
    return s
  })

  const roamingRouteIDMap = computed(() => {
    const m = new Map<number, RoamingDeviceDTO>()
    for (const d of roamingDevices.value) {
      for (const b of d.consumer_bindings ?? []) {
        if (b.route_id > 0) m.set(b.route_id, d)
      }
    }
    return m
  })

  function resolveNodeName(nodeId: string): string {
    return nodes.value.find((n) => n.node_id === nodeId)?.name ?? nodeId
  }

  function resolveDeviceName(epId: string): string {
    for (const d of roamingDevices.value) {
      if ((d.supported_aps ?? []).some((ap) => ap.endpoint_id === epId)) {
        return d.name
      }
    }
    for (const n of nodes.value) {
      const ep = (n.endpoints ?? []).find((e) => e.endpoint_id === epId)
      if (ep) return ep.name
    }
    return epId
  }

  function upsertRoamingDeviceLocal(dev: RoamingDeviceDTO): void {
    const idx = roamingDevices.value.findIndex((d) => d.device_id === dev.device_id)
    if (idx >= 0) roamingDevices.value[idx] = dev
    else roamingDevices.value.push(dev)
    roamingDevices.value.sort((a, b) => a.name.localeCompare(b.name))
  }

  async function refreshAll(): Promise<void> {
    loading.value = true
    error.value = null
    try {
      const [n, r, h, rd, rc] = await Promise.all([
        antportApi.listNodes(),
        antportApi.listRoutes(),
        antportApi.listHotkeys(),
        antportApi.listRoamingDevices().catch(() => [] as RoamingDeviceDTO[]),
        antportApi.getRoamingConfig().catch(() => null)
      ])
      nodes.value = n ?? []
      routes.value = r ?? []
      hotkeys.value = h ?? []
      roamingDevices.value = rd ?? []
      roamingConfig.value = rc
    } catch (e) {
      error.value = e instanceof Error ? e.message : String(e)
    } finally {
      loading.value = false
    }
  }

  function handleEvent(evt: ServerEvent): void {
    switch (evt.type) {
      case 'node.online':
      case 'node.offline':
      case 'endpoint.updated': {
        const node = evt.payload as AgentNodeDTO
        if (!node || !node.node_id) {
          void refreshAll()
          return
        }
        if ((evt.payload as { deleted?: string }).deleted === 'true') {
          nodes.value = nodes.value.filter((n) => n.node_id !== node.node_id)
          return
        }
        const idx = nodes.value.findIndex((n) => n.node_id === node.node_id)
        if (idx >= 0) nodes.value[idx] = node
        else nodes.value.push(node)
        break
      }
      case 'route.updated': {
        const rt = evt.payload as RouteDTO
        if (!rt || !rt.route_id) return
        const idx = routes.value.findIndex((r) => r.route_id === rt.route_id)
        if (idx >= 0) routes.value[idx] = rt
        else routes.value.push(rt)
        break
      }
      case 'route.deleted': {
        const rt = evt.payload as RouteDTO
        if (!rt) return
        routes.value = routes.value.filter((r) => r.route_id !== rt.route_id)
        break
      }
      case 'metrics.rtt': {
        const p = evt.payload as {
          node_id: string
          ctrl_rtt_us: number
          route_peer_rtt_us?: Record<string, number>
        }
        const node = nodes.value.find((n) => n.node_id === p.node_id)
        if (node) node.ctrl_rtt_us = p.ctrl_rtt_us
        if (p.route_peer_rtt_us) {
          for (const [rid, rtt] of Object.entries(p.route_peer_rtt_us)) {
            const rt = routes.value.find((r) => r.route_id === Number(rid))
            if (rt) rt.peer_rtt_us = rtt
          }
        }
        break
      }
      case 'roaming.config.updated': {
        roamingConfig.value = evt.payload as RoamingClusterConfigDTO
        break
      }
      case 'roaming.device.updated': {
        const dev = evt.payload as RoamingDeviceDTO
        if (dev && dev.device_id) {
          upsertRoamingDeviceLocal(dev)
        }
        break
      }
      case 'roaming.device.deleted': {
        const p = evt.payload as { device_id?: string }
        if (p?.device_id) {
          roamingDevices.value = roamingDevices.value.filter((d) => d.device_id !== p.device_id)
          delete roamingHandoverNotice.value[p.device_id]
        }
        break
      }
      case 'roaming.handover.started': {
        const p = evt.payload as {
          device_id: string
          from_ap_node_id: string
          to_ap_node_id: string
        }
        if (p?.device_id) {
          const from = resolveNodeName(p.from_ap_node_id)
          const to = resolveNodeName(p.to_ap_node_id)
          roamingHandoverNotice.value[p.device_id] = `正在从 ${from} 切换至 ${to}...`
        }
        break
      }
      case 'roaming.handover.completed': {
        const p = evt.payload as {
          device_id: string
          from_ap_node_id: string
          to_ap_node_id: string
        }
        if (p?.device_id) {
          const to = resolveNodeName(p.to_ap_node_id)
          roamingHandoverNotice.value[p.device_id] = `已切换至 ${to}`
          const id = p.device_id
          setTimeout(() => {
            if (roamingHandoverNotice.value[id] === `已切换至 ${to}`) {
              delete roamingHandoverNotice.value[id]
            }
          }, 2600)
        }
        break
      }
      case 'roaming.identity.result': {
        const p = evt.payload as {
          node_id: string
          adapter?: AgentNodeDTO['bt_adapter']
        }
        if (p?.node_id && p.adapter) {
          const node = nodes.value.find((n) => n.node_id === p.node_id)
          if (node) node.bt_adapter = p.adapter
        }
        break
      }
      case 'roaming.rssi.tick': {
        const ticks = evt.payload as Array<{
          device_id: string
          node_id: string
          rssi_dbm: number
          filtered_rssi_dbm: number
          has_rssi?: boolean
          gatt_rtt_ms?: number
          gatt_loss_pct?: number
          gatt_probe_count?: number
          has_gatt_quality?: boolean
          gatt_probe_paused?: boolean
          last_seen_at?: string
        }>
        if (!Array.isArray(ticks)) break
        for (const t of ticks) {
          const dev = roamingDevices.value.find((d) => d.device_id === t.device_id)
          if (!dev) continue
          const ap = dev.supported_aps.find((a) => a.node_id === t.node_id)
          if (!ap) continue
          if (t.has_rssi ?? (!t.has_gatt_quality && !t.gatt_probe_paused)) {
            ap.rssi_dbm = t.rssi_dbm
            ap.filtered_rssi_dbm = t.filtered_rssi_dbm
            ap.has_rssi = true
          }
          if (t.has_gatt_quality) {
            ap.gatt_rtt_ms = t.gatt_rtt_ms
            ap.gatt_loss_pct = t.gatt_loss_pct
            ap.gatt_probe_count = t.gatt_probe_count
            ap.has_gatt_quality = true
            ap.gatt_probe_paused = false
          }
          if (t.gatt_probe_paused) {
            ap.has_gatt_quality = false
            ap.gatt_probe_paused = true
            if (t.has_rssi === false) ap.has_rssi = false
          }
          if (t.last_seen_at) ap.last_seen_at = t.last_seen_at
        }
        break
      }
    }
  }

  function startRealtime(): void {
    if (wsClient) return
    wsClient = new AntPortEventClient()
    unsubStatus = wsClient.onStatus((ok) => {
      wsConnected.value = ok
    })
    unsubscribe = wsClient.subscribe((evt) => {
      wsConnected.value = true
      handleEvent(evt)
    })
    wsClient.connect()
  }

  function stopRealtime(): void {
    unsubscribe?.()
    unsubscribe = null
    unsubStatus?.()
    unsubStatus = null
    wsClient?.disconnect()
    wsClient = null
    wsConnected.value = false
  }

  return {
    nodes,
    routes,
    hotkeys,
    roamingDevices,
    roamingConfig,
    roamingHandoverNotice,
    loading,
    error,
    wsConnected,
    onlineNodes,
    activeRoutes,
    sourceEndpoints,
    sinkEndpoints,
    roamingMACSet,
    roamingEndpointIDSet,
    roamingRouteIDMap,
    resolveNodeName,
    resolveDeviceName,
    upsertRoamingDeviceLocal,
    refreshAll,
    startRealtime,
    stopRealtime
  }
})
