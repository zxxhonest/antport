<script setup lang="ts">
import { antportApi } from '@/api/client'
import TopologyGraph from '@/components/TopologyGraph.vue'
import type { RouteDTO, ShareMode } from '@/api/types'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

function nodeName(epId: string): string {
  const nid = epId.split('/')[0]
  return store.resolveNodeName(nid)
}

function deviceName(epId: string): string {
  return store.resolveDeviceName(epId)
}

async function toggleMode(r: RouteDTO): Promise<void> {
  const nextMode: ShareMode = r.share_mode === 'MIRROR' ? 'EXCLUSIVE' : 'MIRROR'
  const roamDev = store.roamingRouteIDMap.get(r.route_id)
  if (roamDev) {
    const binding = roamDev.consumer_bindings.find((b) => b.route_id === r.route_id)
    await antportApi.assignRoamingConsumer(roamDev.device_id, {
      action: 'set_mode',
      consumer_node_id: binding?.consumer_node_id ?? '',
      share_mode: nextMode
    })
    await store.refreshAll()
    return
  }
  const targetNodeId = r.sink_ref.split('/')[0]
  await antportApi.deleteRoute(r.route_id)
  await antportApi.createRoute({
    source_ref: r.source_ref,
    target_node_id: targetNodeId,
    share_mode: nextMode,
    modifier_profile: r.modifier_profile
  })
  await store.refreshAll()
}

async function detach(routeId: number): Promise<void> {
  await antportApi.deleteRoute(routeId)
  await store.refreshAll()
}
</script>

<template>
  <section>
    <h1 class="page-title">AntPort 总览</h1>
    <p class="page-sub">控制面集中于 antportd，数据流在终端之间直连传输。</p>

    <div class="grid-kpi">
      <div class="card kpi-card">
        <div class="kpi-label">在线终端</div>
        <div class="kpi-value">{{ store.onlineNodes.length }} <span style="font-size: 14px; color: var(--text-muted)">/ {{ store.nodes.length }}</span></div>
      </div>
      <RouterLink to="/roaming" class="card kpi-card" style="display: block">
        <div class="kpi-label">漫游蓝牙设备</div>
        <div class="kpi-value" style="color: var(--accent)">{{ store.roamingDevices.length }}</div>
      </RouterLink>
      <div class="card kpi-card">
        <div class="kpi-label">活跃挂载</div>
        <div class="kpi-value" style="color: var(--ok)">{{ store.activeRoutes.length }}</div>
      </div>
      <div class="card kpi-card">
        <div class="kpi-label">节点绑定外设</div>
        <div class="kpi-value">{{ store.nodes.reduce((sum, n) => sum + (n.bluetooth_devices?.length ?? 0) + (n.audio_devices ?? []).filter((a) => a.transport !== 'VIRTUAL').length, 0) }}</div>
      </div>
    </div>

    <div v-if="store.routes.length > 0" class="card" style="margin-bottom: 14px">
      <div class="section-title">
        <span>当前活跃挂载</span>
        <RouterLink to="/routes" style="font-size: 12px; color: var(--accent)">管理全部 →</RouterLink>
      </div>
      <div v-for="r in store.routes" :key="r.route_id" class="sub-card">
        <div class="route-card-head">
          <div style="display: flex; gap: 6px; align-items: center; flex-wrap: wrap">
            <span class="mono" style="color: var(--text-muted)">#{{ r.route_id }}</span>
            <span class="badge" :class="r.media_type === 'AUDIO' ? 'badge-ok' : 'badge-off'">{{ r.media_type }}</span>
            <span class="badge" :class="r.share_mode === 'MIRROR' ? 'badge-ok' : 'badge-accent'">
              {{ r.share_mode === 'MIRROR' ? '复制' : '独占' }}
            </span>
          </div>
          <span v-if="r.peer_rtt_us" class="mono" style="color: var(--ok)">
            {{ (r.peer_rtt_us / 1000).toFixed(2) }} ms
          </span>
        </div>
        <div class="route-card-flow">
          <strong>{{ deviceName(r.source_ref) }}</strong>
          <span style="color: var(--text-muted); font-size: 12px">→</span>
          <strong>{{ nodeName(r.sink_ref) }}</strong>
        </div>
        <div class="route-card-actions">
          <button class="btn btn-sm" @click="toggleMode(r)">
            切为{{ r.share_mode === 'MIRROR' ? '独占' : '复制' }}
          </button>
          <button class="btn btn-danger btn-sm" @click="detach(r.route_id)">卸载释放</button>
        </div>
      </div>
    </div>

    <TopologyGraph />
  </section>
</template>
