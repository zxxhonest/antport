<script setup lang="ts">
import { antportApi } from '@/api/client'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

async function removeNode(nodeId: string): Promise<void> {
  await antportApi.deleteNode(nodeId)
  await store.refreshAll()
}
</script>

<template>
  <section>
    <h1 class="page-title">终端与能力端点</h1>
    <p class="page-sub">每台终端统一运行 ant-agent，同时提供逻辑 Worker（输入源）与逻辑 Client（输出端）能力。</p>

    <div v-if="store.nodes.length === 0" class="card" style="text-align: center; color: var(--text-muted); padding: 40px">
      暂无已注册终端。
    </div>

    <div class="grid-cards">
      <div v-for="n in store.nodes" :key="n.node_id" class="card">
        <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 10px">
          <div>
            <strong style="font-size: 16px">{{ n.name }}</strong>
            <div class="mono" style="color: var(--text-muted)">{{ n.node_id }}</div>
          </div>
          <span class="badge" :class="n.status === 'ONLINE' ? 'badge-ok' : 'badge-off'">{{ n.status }}</span>
        </div>

        <div style="display: flex; gap: 8px; flex-wrap: wrap; margin-bottom: 12px">
          <span class="badge badge-accent">{{ n.os_type }}</span>
          <span class="badge badge-off">{{ n.location_tag || 'Default' }}</span>
          <span v-if="n.ctrl_rtt_us" class="badge badge-off">
            控制面 {{ (n.ctrl_rtt_us / 1000).toFixed(2) }} ms
          </span>
        </div>

        <div style="margin-bottom: 10px; font-size: 12px; color: var(--text-muted)">
          <div>直连地址：<span class="mono">{{ (n.data_plane_addrs ?? []).join(', ') || '-' }}</span></div>
          <div>证书指纹：<span class="mono">{{ n.cert_fingerprint?.slice(0, 20) }}...</span></div>
        </div>

        <div style="border-top: 1px solid var(--border); padding-top: 10px; margin-bottom: 10px">
          <div style="font-size: 12px; color: var(--text-muted); margin-bottom: 6px">能力端点</div>
          <div
            v-for="ep in n.endpoints ?? []"
            :key="ep.endpoint_id"
            style="display: flex; justify-content: space-between; align-items: center; padding: 4px 0; font-size: 13px"
          >
            <span>{{ ep.name }}</span>
            <span class="badge" :class="ep.direction === 'SOURCE' ? 'badge-warn' : 'badge-accent'">
              {{ ep.logical_role }} · {{ ep.direction }} · {{ ep.transport }}
            </span>
          </div>
        </div>

        <div v-if="n.status === 'OFFLINE'" style="display: flex; justify-content: flex-end">
          <button class="btn btn-danger" @click="removeNode(n.node_id)">移除离线节点</button>
        </div>
      </div>
    </div>
  </section>
</template>
