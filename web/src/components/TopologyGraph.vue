<script setup lang="ts">
import { computed } from 'vue'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

interface PlacedNode {
  node_id: string
  name: string
  os_type: string
  online: boolean
  x: number
  y: number
}

interface PlacedRoaming {
  device_id: string
  name: string
  track: string
  simulated: boolean
  x: number
  y: number
}

const width = 760
const hasRoaming = computed(() => store.roamingDevices.length > 0)
const height = computed(() => (hasRoaming.value ? 390 : 300))

const placedNodes = computed<PlacedNode[]>(() => {
  const list = store.nodes
  if (list.length === 0) return []
  if (hasRoaming.value) {
    // Place AP/terminal nodes cleanly along the lower row so independent floating roaming devices
    // stand clearly above them without visual ownership ambiguity.
    const y = 315
    const usable = width - 140
    return list.map((n, i) => ({
      node_id: n.node_id,
      name: n.name,
      os_type: n.os_type,
      online: n.status === 'ONLINE',
      x: list.length === 1 ? width / 2 : 70 + (usable * i) / (list.length - 1),
      y
    }))
  }
  const cx = width / 2
  const cy = height.value / 2
  const rx = Math.min(250, Math.max(130, list.length * 60))
  const ry = 95
  return list.map((n, i) => {
    const angle = (2 * Math.PI * i) / list.length - Math.PI / 2
    return {
      node_id: n.node_id,
      name: n.name,
      os_type: n.os_type,
      online: n.status === 'ONLINE',
      x: list.length === 1 ? cx : cx + rx * Math.cos(angle),
      y: list.length === 1 ? cy : cy + ry * Math.sin(angle)
    }
  })
})

const placedRoaming = computed<PlacedRoaming[]>(() => {
  const list = store.roamingDevices
  if (list.length === 0) return []
  const y = 78
  const usable = width - 180
  return list.map((d, i) => ({
    device_id: d.device_id,
    name: d.name,
    track: d.roaming_track === 'ble_identity_clone' ? 'BLE 漫游' : '经典多配',
    simulated: Boolean(d.simulated),
    x: list.length === 1 ? width / 2 : 90 + (usable * i) / (list.length - 1),
    y
  }))
})

function findNodePos(nodeId: string): PlacedNode | undefined {
  return placedNodes.value.find((p) => p.node_id === nodeId)
}

function findNodePosByEndpoint(epId: string): PlacedNode | undefined {
  const nodeId = epId.split('/')[0]
  return findNodePos(nodeId)
}

const roamingLinks = computed(() => {
  const links: Array<{
    key: string
    kind: 'rf-active' | 'rf-standby' | 'consumer'
    share_mode?: string
    label: string
    x1: number
    y1: number
    x2: number
    y2: number
    mx: number
    my: number
  }> = []

  for (const dev of store.roamingDevices) {
    const rp = placedRoaming.value.find((r) => r.device_id === dev.device_id)
    if (!rp) continue

    if (dev.active_ap_node_id) {
      const apPos = findNodePos(dev.active_ap_node_id)
      const apState = dev.supported_aps.find((a) => a.node_id === dev.active_ap_node_id)
      if (apPos) {
        const rssi = apState?.has_rssi ? ` ${apState.filtered_rssi_dbm ?? apState.rssi_dbm}dBm` : ''
        links.push({
          key: `rf-${dev.device_id}-${apPos.node_id}`,
          kind: 'rf-active',
          label: `RF${rssi}`,
          x1: apPos.x - 18,
          y1: apPos.y - 30,
          x2: rp.x - 18,
          y2: rp.y + 28,
          mx: (apPos.x + rp.x) / 2 - 22,
          my: (apPos.y + rp.y) / 2 - 12
        })
      }
    }

    if (dev.standby_ap_node_id && dev.standby_ap_node_id !== dev.active_ap_node_id) {
      const sbPos = findNodePos(dev.standby_ap_node_id)
      if (sbPos) {
        links.push({
          key: `sb-${dev.device_id}-${sbPos.node_id}`,
          kind: 'rf-standby',
          label: '副连',
          x1: sbPos.x,
          y1: sbPos.y - 30,
          x2: rp.x,
          y2: rp.y + 28,
          mx: (sbPos.x + rp.x) / 2,
          my: (sbPos.y + rp.y) / 2
        })
      }
    }

    for (const b of dev.consumer_bindings ?? []) {
      const cp = findNodePos(b.consumer_node_id)
      if (!cp) continue
      const rtt = b.peer_rtt_us ? ` ${(b.peer_rtt_us / 1000).toFixed(1)}ms` : ''
      const modeLabel = b.share_mode === 'MIRROR' ? '复制' : '独占'
      const suffix = b.status === 'LOCAL' ? '(本机)' : b.status === 'SIMULATED' ? '(模拟)' : rtt
      links.push({
        key: `use-${dev.device_id}-${b.consumer_node_id}`,
        kind: 'consumer',
        share_mode: b.share_mode,
        label: `${modeLabel}${suffix}`,
        x1: rp.x + 18,
        y1: rp.y + 28,
        x2: cp.x + 18,
        y2: cp.y - 30,
        mx: (rp.x + cp.x) / 2 + 22,
        my: (rp.y + cp.y) / 2 + 12
      })
    }
  }
  return links
})

// Hide direct node-to-node edges already represented via a roaming device pill.
const edges = computed(() =>
  store.routes
    .filter((r) => !store.roamingRouteIDMap.has(r.route_id))
    .map((r) => {
      const from = findNodePosByEndpoint(r.source_ref)
      const to = findNodePosByEndpoint(r.sink_ref)
      if (!from || !to) return null
      const devName = store.resolveDeviceName(r.source_ref)
      return {
        route_id: r.route_id,
        epoch: r.epoch,
        share_mode: r.share_mode ?? 'EXCLUSIVE',
        label: `${r.share_mode === 'MIRROR' ? '复制' : '独占'} · ${devName || '#' + r.route_id}`,
        status: r.status,
        rtt_ms: r.peer_rtt_us ? (r.peer_rtt_us / 1000).toFixed(2) : null,
        x1: from.x,
        y1: from.y,
        x2: to.x,
        y2: to.y,
        mx: (from.x + to.x) / 2,
        my: (from.y + to.y) / 2
      }
    })
    .filter((e): e is NonNullable<typeof e> => e !== null)
)
</script>

<template>
  <div class="card">
    <div class="section-title" style="flex-wrap: wrap">
      <span>直连拓扑图</span>
      <span style="font-size: 11px; color: var(--text-muted)">
        <template v-if="hasRoaming">紫框：独立漫游设备 · 绿虚线：复制 / RF · </template>蓝实线：独占
      </span>
    </div>

    <div v-if="placedNodes.length === 0 && placedRoaming.length === 0" class="empty-state">
      暂无终端接入。前往「设置」生成入网口令，并运行 <span class="mono">ant-agent join</span>。
    </div>

    <div v-else class="topology-scroll">
      <svg :viewBox="`0 0 ${width} ${height}`" :style="{ width: '100%', minWidth: '520px', maxHeight: hasRoaming ? '410px' : '320px', display: 'block' }">
        <defs>
          <marker id="arrow-active" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">
            <polygon points="0 0, 10 3.5, 0 7" fill="#4f8cff" />
          </marker>
          <marker id="arrow-mirror" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">
            <polygon points="0 0, 10 3.5, 0 7" fill="#22c55e" />
          </marker>
          <marker id="arrow-rf" markerWidth="9" markerHeight="6" refX="8" refY="3" orient="auto">
            <polygon points="0 0, 9 3, 0 6" fill="#a78bfa" />
          </marker>
          <marker id="arrow-idle" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">
            <polygon points="0 0, 10 3.5, 0 7" fill="#475569" />
          </marker>
        </defs>

        <!-- Direct Host-to-Host Routes -->
        <g v-for="e in edges" :key="e.route_id">
          <line
            :x1="e.x1"
            :y1="e.y1"
            :x2="e.x2"
            :y2="e.y2"
            :stroke="e.status === 'ACTIVE' ? (e.share_mode === 'MIRROR' ? '#22c55e' : '#4f8cff') : '#475569'"
            :stroke-width="e.status === 'ACTIVE' ? 3 : 1.5"
            :stroke-dasharray="e.status === 'ACTIVE' ? (e.share_mode === 'MIRROR' ? '8 4' : '') : '6 6'"
            :marker-end="e.status === 'ACTIVE' ? (e.share_mode === 'MIRROR' ? 'url(#arrow-mirror)' : 'url(#arrow-active)') : 'url(#arrow-idle)'"
          />
          <rect :x="e.mx - 78" :y="e.my - 12" width="156" height="24" rx="8" fill="#0b1020" stroke="#253052" />
          <text :x="e.mx" :y="e.my + 4" text-anchor="middle" :fill="e.share_mode === 'MIRROR' ? '#86efac' : '#93c5fd'" font-size="11">
            {{ e.label }} {{ e.rtt_ms ? e.rtt_ms + 'ms' : '' }}
          </text>
        </g>

        <!-- Roaming Device RF Ingress & Consumer Links -->
        <g v-for="l in roamingLinks" :key="l.key">
          <line
            :x1="l.x1"
            :y1="l.y1"
            :x2="l.x2"
            :y2="l.y2"
            :stroke="l.kind === 'rf-active' ? '#a78bfa' : l.kind === 'rf-standby' ? '#64748b' : (l.share_mode === 'MIRROR' ? '#22c55e' : '#4f8cff')"
            :stroke-width="l.kind === 'rf-standby' ? 1.5 : 2.5"
            :stroke-dasharray="l.kind === 'rf-active' ? '5 4' : l.kind === 'rf-standby' ? '3 5' : (l.share_mode === 'MIRROR' ? '8 4' : '')"
            :marker-end="l.kind === 'rf-active' ? 'url(#arrow-rf)' : l.kind === 'consumer' ? (l.share_mode === 'MIRROR' ? 'url(#arrow-mirror)' : 'url(#arrow-active)') : ''"
          />
          <rect :x="l.mx - 46" :y="l.my - 10" width="92" height="20" rx="6" fill="#0b1020" stroke="#253052" />
          <text
            :x="l.mx"
            :y="l.my + 4"
            text-anchor="middle"
            :fill="l.kind === 'rf-active' ? '#c4b5fd' : l.kind === 'rf-standby' ? '#94a3b8' : (l.share_mode === 'MIRROR' ? '#86efac' : '#93c5fd')"
            font-size="10"
          >
            {{ l.label }}
          </text>
        </g>

        <!-- Independent Floating Roaming Devices -->
        <g v-for="r in placedRoaming" :key="r.device_id" :transform="`translate(${r.x}, ${r.y})`">
          <rect x="-86" y="-28" width="172" height="56" rx="28" fill="#1e1b4b" stroke="#818cf8" stroke-width="2" />
          <text x="0" y="-4" text-anchor="middle" fill="#eef2ff" font-size="13" font-weight="600">
            {{ r.name.length > 14 ? r.name.slice(0, 14) + '…' : r.name }}
          </text>
          <text x="0" y="14" text-anchor="middle" fill="#c7d2fe" font-size="10">
            {{ r.track }}{{ r.simulated ? ' · 模拟' : '' }}
          </text>
        </g>

        <!-- Terminal / AP Nodes -->
        <g v-for="n in placedNodes" :key="n.node_id" :transform="`translate(${n.x}, ${n.y})`">
          <rect
            x="-76"
            y="-30"
            width="152"
            height="60"
            rx="12"
            fill="#1b2440"
            :stroke="n.online ? '#22c55e' : '#475569'"
            stroke-width="2"
          />
          <text x="0" y="-4" text-anchor="middle" fill="#e6ecff" font-size="14" font-weight="600">
            {{ n.name }}
          </text>
          <text x="0" y="16" text-anchor="middle" fill="#8fa0c7" font-size="11">
            {{ n.os_type.toUpperCase() }} · {{ n.online ? 'ONLINE' : 'OFFLINE' }}
          </text>
        </g>
      </svg>
    </div>
  </div>
</template>
