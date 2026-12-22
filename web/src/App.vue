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
    <!-- Top Header (full nav on desktop, compact bar on mobile) -->
    <header class="antport-nav">
      <RouterLink to="/" class="brand">
        <AntLogo :size="26" />
        <span>AntPort</span>
      </RouterLink>

      <nav class="nav-links" aria-label="主导航">
        <RouterLink to="/">概览</RouterLink>
        <RouterLink to="/roaming">
          漫游设备
          <span v-if="store.roamingDevices.length > 0" class="nav-count">{{ store.roamingDevices.length }}</span>
        </RouterLink>
        <RouterLink to="/nodes">终端与外设</RouterLink>
        <RouterLink to="/routes">设备挂载</RouterLink>
        <RouterLink to="/settings">系统设置</RouterLink>
      </nav>

      <div class="header-actions">
        <span class="ws-badge" :title="store.wsConnected ? '实时同步中' : '连接已断开'">
          <span class="ws-dot" :class="{ online: store.wsConnected }" />
          <span class="ws-label">{{ store.wsConnected ? '实时同步' : '已断开' }}</span>
        </span>
        <button class="btn btn-refresh-icon" aria-label="刷新" @click="store.refreshAll()">
          <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M21 12a9 9 0 1 1-2.64-6.36" />
            <polyline points="21 3 21 9 15 9" />
          </svg>
          <span class="refresh-label">刷新</span>
        </button>
      </div>
    </header>

    <main class="antport-main">
      <div v-if="store.error" class="error-banner">{{ store.error }}</div>
      <RouterView />
    </main>

    <!-- Fixed Bottom Tab Bar (mobile only) -->
    <nav class="bottom-nav" aria-label="底部导航">
      <RouterLink to="/">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
          <rect x="3" y="3" width="7" height="7" rx="1.5" />
          <rect x="14" y="3" width="7" height="7" rx="1.5" />
          <rect x="3" y="14" width="7" height="7" rx="1.5" />
          <rect x="14" y="14" width="7" height="7" rx="1.5" />
        </svg>
        <span>总览</span>
      </RouterLink>
      <RouterLink to="/roaming">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
          <path d="M4.9 19.1C1 15.2 1 8.8 4.9 4.9" />
          <path d="M7.8 16.2c-2.3-2.3-2.3-6.1 0-8.5" />
          <circle cx="12" cy="12" r="2" />
          <path d="M16.2 7.8c2.3 2.3 2.3 6.1 0 8.5" />
          <path d="M19.1 4.9C23 8.8 23 15.1 19.1 19" />
        </svg>
        <span>漫游</span>
      </RouterLink>
      <RouterLink to="/nodes">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
          <rect x="2" y="4" width="20" height="12" rx="2" />
          <path d="M8 20h8M12 16v4" />
        </svg>
        <span>外设</span>
      </RouterLink>
      <RouterLink to="/routes">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
          <path d="M8 7h8M8 17h8" />
          <circle cx="5" cy="7" r="2.5" />
          <circle cx="19" cy="7" r="2.5" />
          <circle cx="5" cy="17" r="2.5" />
          <circle cx="19" cy="17" r="2.5" />
        </svg>
        <span>挂载</span>
      </RouterLink>
      <RouterLink to="/settings">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
          <circle cx="12" cy="12" r="3" />
          <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h0a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h0a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v0a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" />
        </svg>
        <span>设置</span>
      </RouterLink>
    </nav>
  </div>
</template>
