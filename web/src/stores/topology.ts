import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { antportApi } from '@/api/client'
import { AntPortEventClient } from '@/api/ws'
import type { AgentNodeDTO, HotkeySlotDTO, RouteDTO, ServerEvent } from '@/api/types'

export const useTopologyStore = defineStore('topology', () => {
  const nodes = ref<AgentNodeDTO[]>([])
  const routes = ref<RouteDTO[]>([])
  const hotkeys = ref<HotkeySlotDTO[]>([])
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

  async function refreshAll(): Promise<void> {
    loading.value = true
    error.value = null
    try {
      const [n, r, h] = await Promise.all([
        antportApi.listNodes(),
        antportApi.listRoutes(),
        antportApi.listHotkeys()
      ])
      nodes.value = n ?? []
      routes.value = r ?? []
      hotkeys.value = h ?? []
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
    loading,
    error,
    wsConnected,
    onlineNodes,
    activeRoutes,
    sourceEndpoints,
    sinkEndpoints,
    refreshAll,
    startRealtime,
    stopRealtime
  }
})
