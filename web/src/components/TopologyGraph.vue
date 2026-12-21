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

const width = 760
const height = 300

const placedNodes = computed<PlacedNode[]>(() => {
  const list = store.nodes
  if (list.length === 0) return []
  const cx = width / 2
  const cy = height / 2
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

function findNodePosByEndpoint(epId: string): PlacedNode | undefined {
  const nodeId = epId.split('/')[0]
  return placedNodes.value.find((p) => p.node_id === nodeId)
}

function deviceLabel(epId: string): string {
  for (const n of store.nodes) {
    const ep = (n.endpoints ?? []).find((e) => e.endpoint_id === epId)
    if (ep) return ep.name
  }
  return ''
}

const edges = computed(() =>
  store.routes
    .map((r) => {
      const from = findNodePosByEndpoint(r.source_ref)
      const to = findNodePosByEndpoint(r.sink_ref)
      if (!from || !to) return null
      const devName = deviceLabel(r.source_ref)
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
      <span style="font-size: 11px; color: var(--text-muted)">蓝实线：独占 · 绿虚线：复制</span>
    </div>

    <div v-if="placedNodes.length === 0" class="empty-state">
      暂无终端接入。前往「设置」生成入网口令，并运行 <span class="mono">ant-agent join</span>。
    </div>

    <div v-else class="topology-scroll">
      <svg :viewBox="`0 0 ${width} ${height}`" style="width: 100%; min-width: 520px; max-height: 320px; display: block">
        <defs>
          <marker id="arrow-active" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">
            <polygon points="0 0, 10 3.5, 0 7" fill="#4f8cff" />
          </marker>
          <marker id="arrow-mirror" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">
            <polygon points="0 0, 10 3.5, 0 7" fill="#22c55e" />
          </marker>
          <marker id="arrow-idle" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">
            <polygon points="0 0, 10 3.5, 0 7" fill="#475569" />
          </marker>
        </defs>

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

        <g v-for="n in placedNodes" :key="n.node_id" :transform="`translate(${n.x}, ${n.y})`">
          <rect
            x="-82"
            y="-30"
            width="164"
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
