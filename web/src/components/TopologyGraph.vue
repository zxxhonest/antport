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

const width = 820
const height = 340

const placedNodes = computed<PlacedNode[]>(() => {
  const list = store.nodes
  if (list.length === 0) return []
  const cx = width / 2
  const cy = height / 2
  const rx = Math.min(280, Math.max(140, list.length * 60))
  const ry = 105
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

const edges = computed(() =>
  store.routes
    .map((r) => {
      const from = findNodePosByEndpoint(r.source_ref)
      const to = findNodePosByEndpoint(r.sink_ref)
      if (!from || !to) return null
      return {
        route_id: r.route_id,
        epoch: r.epoch,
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
    <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 10px">
      <strong>Agent-to-Agent 直连拓扑图</strong>
      <span style="font-size: 12px; color: var(--text-muted)">实线为直连数据面，虚线为挂起路由</span>
    </div>

    <div v-if="placedNodes.length === 0" style="padding: 48px 0; text-align: center; color: var(--text-muted)">
      暂无终端接入。前往「系统设置」生成入网 Token，并运行 <span class="mono">ant-agent join</span>。
    </div>

    <svg v-else :viewBox="`0 0 ${width} ${height}`" style="width: 100%; max-height: 360px">
      <defs>
        <marker id="arrow-active" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">
          <polygon points="0 0, 10 3.5, 0 7" fill="#4f8cff" />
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
          :stroke="e.status === 'ACTIVE' ? '#4f8cff' : '#475569'"
          :stroke-width="e.status === 'ACTIVE' ? 3 : 1.5"
          :stroke-dasharray="e.status === 'ACTIVE' ? '' : '6 6'"
          :marker-end="e.status === 'ACTIVE' ? 'url(#arrow-active)' : 'url(#arrow-idle)'"
        />
        <rect :x="e.mx - 44" :y="e.my - 12" width="88" height="22" rx="6" fill="#0b1020" stroke="#253052" />
        <text :x="e.mx" :y="e.my + 3" text-anchor="middle" fill="#93c5fd" font-size="11">
          #{{ e.route_id }} {{ e.rtt_ms ? e.rtt_ms + 'ms' : 'e' + e.epoch }}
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
        <text x="0" y="-4" text-anchor="middle" fill="#e6ecff" font-size="13" font-weight="600">
          {{ n.name }}
        </text>
        <text x="0" y="16" text-anchor="middle" fill="#8fa0c7" font-size="11">
          {{ n.os_type.toUpperCase() }} · {{ n.online ? 'ONLINE' : 'OFFLINE' }}
        </text>
      </g>
    </svg>
  </div>
</template>
