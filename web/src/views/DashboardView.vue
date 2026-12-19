<script setup lang="ts">
import TopologyGraph from '@/components/TopologyGraph.vue'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()
</script>

<template>
  <section>
    <h1 class="page-title">AntPort 总览</h1>
    <p class="page-sub">控制面集中于 antportd，键鼠与音频数据流在局域网 ant-agent 之间直连传输。</p>

    <div class="grid-kpi">
      <div class="card">
        <div class="kpi-label">在线终端</div>
        <div class="kpi-value">{{ store.onlineNodes.length }} / {{ store.nodes.length }}</div>
      </div>
      <div class="card">
        <div class="kpi-label">活跃直连路由</div>
        <div class="kpi-value">{{ store.activeRoutes.length }}</div>
      </div>
      <div class="card">
        <div class="kpi-label">输入源端点 (Worker)</div>
        <div class="kpi-value">{{ store.sourceEndpoints.length }}</div>
      </div>
      <div class="card">
        <div class="kpi-label">输出端端点 (Client)</div>
        <div class="kpi-value">{{ store.sinkEndpoints.length }}</div>
      </div>
    </div>

    <TopologyGraph />
  </section>
</template>
