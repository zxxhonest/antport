<script setup lang="ts">
import { onMounted, onUnmounted } from 'vue'
import { RouterLink, RouterView } from 'vue-router'
import AntLogo from '@/components/AntLogo.vue'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

onMounted(() => {
  void store.refreshAll()
  store.startRealtime()
})

onUnmounted(() => {
  store.stopRealtime()
})
</script>

<template>
  <div class="antport-shell">
    <header class="antport-nav">
      <div class="brand">
        <AntLogo :size="26" />
        <span>AntPort</span>
      </div>
      <nav class="nav-links">
        <RouterLink to="/">概览</RouterLink>
        <RouterLink to="/nodes">终端与外设</RouterLink>
        <RouterLink to="/routes">设备挂载</RouterLink>
        <RouterLink to="/settings">系统设置</RouterLink>
      </nav>
      <div class="row-actions">
        <span class="ws-badge">
          <span class="ws-dot" :class="{ online: store.wsConnected }" />
          {{ store.wsConnected ? '实时同步' : '已断开' }}
        </span>
        <button class="btn" @click="store.refreshAll()">刷新</button>
      </div>
    </header>
    <main class="antport-main">
      <div v-if="store.error" class="error-banner">{{ store.error }}</div>
      <RouterView />
    </main>
  </div>
</template>
