<script setup lang="ts">
import { computed, ref } from 'vue'
import { antportApi } from '@/api/client'
import type { RoamingAPStateDTO, RoamingDeviceDTO, ShareMode } from '@/api/types'
import { useTopologyStore } from '@/stores/topology'

const props = defineProps<{
  device: RoamingDeviceDTO
}>()

const emit = defineEmits<{
  (e: 'removed', deviceId: string): void
}>()

const store = useTopologyStore()
const draftMode = ref<ShareMode>('EXCLUSIVE')
const busy = ref(false)
const cardError = ref('')

const activeMode = computed<ShareMode>(() => {
  if (props.device.consumer_bindings && props.device.consumer_bindings.length > 0) {
    return props.device.consumer_bindings[0].share_mode
  }
  return draftMode.value
})

const boundNodeIDs = computed(() => {
  return new Set((props.device.consumer_bindings ?? []).map((b) => b.consumer_node_id))
})

const trackLabel = computed(() =>
  props.device.roaming_track === 'ble_identity_clone' ? 'BLE 伪装漫游' : '经典多配漫游'
)

const stateMeta = computed(() => {
  switch (props.device.state) {
    case 'CONNECTED':
      return { label: '已连接', cls: 'badge-ok' }
    case 'HANDING_OVER':
      return { label: '切换中', cls: 'badge-accent' }
    case 'STANDBY':
      return { label: '待机', cls: 'badge-warn' }
    default:
      return { label: '未连接', cls: 'badge-off' }
  }
})

const handoverNotice = computed(() => store.roamingHandoverNotice[props.device.device_id] ?? '')

const consumerSummary = computed(() => {
  const list = props.device.consumer_bindings ?? []
  if (list.length === 0) {
    return '未分配终端（保持蓝牙 AP 在线待机）'
  }
  const names = list.map((b) => {
    const tag = b.status === 'LOCAL' ? ' · 本机' : b.status === 'SIMULATED' ? ' · 模拟' : ''
    return `${b.consumer_node_name} (${b.consumer_os})${tag}`
  })
  const modeText = activeMode.value === 'MIRROR' ? '复制模式' : '独占模式'
  const rttItem = list.find((b) => b.peer_rtt_us && b.peer_rtt_us > 0)
  const rttText = rttItem ? ` · 直连 ${(rttItem.peer_rtt_us! / 1000).toFixed(2)} ms` : ''
  return `当前使用：${names.join('、')} · ${modeText}${rttText}`
})

function apRoleLabel(role: RoamingAPStateDTO['role']): string {
  switch (role) {
    case 'ACTIVE':
      return '主连'
    case 'STANDBY':
      return '副连'
    case 'READY':
      return '就绪'
    case 'BLOCKED':
      return '冷却'
    default:
      return '离线'
  }
}

function rssiBars(ap: RoamingAPStateDTO): { lit: number; cls: string; text: string } {
  if (!ap.has_rssi) return { lit: 0, cls: 'weak', text: '无信号' }
  const dbm = ap.filtered_rssi_dbm ?? ap.rssi_dbm ?? -100
  if (dbm >= -60) return { lit: 4, cls: 'strong', text: `${dbm} dBm` }
  if (dbm >= -72) return { lit: 3, cls: 'strong', text: `${dbm} dBm` }
  if (dbm >= -82) return { lit: 2, cls: 'mid', text: `${dbm} dBm` }
  return { lit: 1, cls: 'weak', text: `${dbm} dBm` }
}

function isAPClickable(ap: RoamingAPStateDTO): boolean {
  if (busy.value) return false
  if (ap.node_id === props.device.active_ap_node_id) return false
  if (!props.device.simulated && !ap.online) return false
  return true
}

async function onSelectAP(ap: RoamingAPStateDTO): Promise<void> {
  if (!isAPClickable(ap)) return
  cardError.value = ''
  busy.value = true
  try {
    const updated = await antportApi.handoverRoamingDevice(props.device.device_id, ap.node_id, 'manual')
    store.upsertRoamingDeviceLocal(updated)
  } catch (e) {
    cardError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function onToggleConsumer(nodeId: string): Promise<void> {
  if (busy.value) return
  cardError.value = ''
  busy.value = true
  try {
    const isBound = boundNodeIDs.value.has(nodeId)
    let updated: RoamingDeviceDTO
    if (activeMode.value === 'MIRROR' && isBound) {
      updated = await antportApi.assignRoamingConsumer(props.device.device_id, {
        action: 'remove',
        consumer_node_id: nodeId
      })
    } else if (activeMode.value === 'EXCLUSIVE' && isBound && props.device.consumer_bindings.length === 1) {
      busy.value = false
      return
    } else {
      updated = await antportApi.assignRoamingConsumer(props.device.device_id, {
        consumer_node_id: nodeId,
        share_mode: activeMode.value
      })
    }
    store.upsertRoamingDeviceLocal(updated)
  } catch (e) {
    cardError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function onReleaseAll(): Promise<void> {
  if (busy.value || props.device.consumer_bindings.length === 0) return
  cardError.value = ''
  busy.value = true
  try {
    const updated = await antportApi.assignRoamingConsumer(props.device.device_id, {
      action: 'release',
      consumer_node_id: 'NONE'
    })
    store.upsertRoamingDeviceLocal(updated)
  } catch (e) {
    cardError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function onSetMode(mode: ShareMode): Promise<void> {
  if (busy.value || activeMode.value === mode) return
  cardError.value = ''
  if (props.device.consumer_bindings.length === 0) {
    draftMode.value = mode
    return
  }
  busy.value = true
  try {
    const updated = await antportApi.assignRoamingConsumer(props.device.device_id, {
      action: 'set_mode',
      consumer_node_id: props.device.consumer_bindings[0]?.consumer_node_id ?? '',
      share_mode: mode
    })
    store.upsertRoamingDeviceLocal(updated)
  } catch (e) {
    cardError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function onRemoveFromPool(): Promise<void> {
  if (busy.value) return
  cardError.value = ''
  busy.value = true
  try {
    await antportApi.deleteRoamingDevice(props.device.device_id)
    emit('removed', props.device.device_id)
    await store.refreshAll()
  } catch (e) {
    cardError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <article class="card roaming-card">
    <!-- Card Header -->
    <div class="roaming-card-head">
      <div style="display: flex; align-items: flex-start; gap: 10px; min-width: 0">
        <span class="roaming-icon" aria-hidden="true">
          <!-- Keyboard -->
          <svg v-if="device.category === 'keyboard' || device.category === 'combo'" viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
            <rect x="2" y="5" width="20" height="14" rx="2" />
            <path d="M6 9h.01M10 9h.01M14 9h.01M18 9h.01M7 13h10" />
          </svg>
          <!-- Mouse -->
          <svg v-else-if="device.category === 'mouse'" viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
            <rect x="6" y="3" width="12" height="18" rx="6" />
            <path d="M12 7v4" />
          </svg>
          <!-- Audio / Headphones -->
          <svg v-else-if="device.media_type === 'AUDIO'" viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
            <path d="M3 18v-6a9 9 0 0 1 18 0v6" />
            <path d="M21 19a2 2 0 0 1-2 2h-1a2 2 0 0 1-2-2v-3a2 2 0 0 1 2-2h3zM3 19a2 2 0 0 0 2 2h1a2 2 0 0 0 2-2v-3a2 2 0 0 0-2-2H3z" />
          </svg>
          <!-- Generic BT -->
          <svg v-else viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
            <path d="m7 7 10 10-5 5V2l5 5L7 17" />
          </svg>
        </span>

        <div style="min-width: 0">
          <div class="roaming-title-row">
            <strong style="font-size: 16px; word-break: break-word">{{ device.name }}</strong>
            <span class="badge" :class="device.roaming_track === 'ble_identity_clone' ? 'badge-accent' : 'badge-ok'">
              {{ trackLabel }}
            </span>
            <span v-if="device.simulated" class="badge badge-warn">模拟</span>
            <span class="badge" :class="stateMeta.cls">{{ stateMeta.label }}</span>
          </div>
          <div class="mono" style="color: var(--text-muted); font-size: 11px; margin-top: 3px">
            MAC: {{ device.device_mac }}
          </div>
        </div>
      </div>

      <button class="btn btn-danger btn-sm" :disabled="busy" title="移出漫游池" @click="onRemoveFromPool">
        移出
      </button>
    </div>

    <div v-if="cardError" class="error-banner" style="margin: 0">{{ cardError }}</div>

    <!-- Upper Zone: RF Ingress Plane (Supported APs) -->
    <div class="roaming-zone">
      <div class="roaming-zone-head">
        <span>支持漫游的 AP（接入面 · 点击切换）</span>
        <span style="font-weight: 500; font-size: 11px">{{ device.supported_aps.length }} 个节点</span>
      </div>

      <div v-if="handoverNotice" class="handover-banner">{{ handoverNotice }}</div>

      <div v-if="device.supported_aps.length === 0" style="font-size: 12px; color: var(--text-muted)">
        暂无支持漫游的 AP 节点
      </div>

      <div v-else class="ap-grid">
        <button
          v-for="ap in device.supported_aps"
          :key="ap.node_id"
          type="button"
          class="ap-pill"
          :class="{
            'is-active': ap.role === 'ACTIVE',
            'is-standby': ap.role === 'STANDBY',
            'is-offline': ap.role === 'OFFLINE'
          }"
          :disabled="!isAPClickable(ap)"
          :title="ap.node_id === device.active_ap_node_id ? '当前活跃接入 AP' : '点击切换至该 AP'"
          @click="onSelectAP(ap)"
        >
          <div class="ap-pill-top">
            <span
              class="ap-dot"
              :class="{
                active: ap.role === 'ACTIVE',
                standby: ap.role === 'STANDBY',
                blocked: ap.role === 'BLOCKED'
              }"
            />
            <span class="ap-name">{{ ap.node_name }}</span>
          </div>
          <div class="ap-pill-meta">
            <span>{{ apRoleLabel(ap.role) }}<template v-if="ap.key_synced && device.roaming_track === 'ble_identity_clone'"> · 密钥就绪</template></span>
            <span style="display: inline-flex; align-items: center; gap: 4px" class="mono">
              <span>{{ rssiBars(ap).text }}</span>
              <span class="signal-bars" :class="rssiBars(ap).cls" aria-hidden="true">
                <span :class="{ lit: rssiBars(ap).lit >= 1 }" />
                <span :class="{ lit: rssiBars(ap).lit >= 2 }" />
                <span :class="{ lit: rssiBars(ap).lit >= 3 }" />
                <span :class="{ lit: rssiBars(ap).lit >= 4 }" />
              </span>
            </span>
          </div>
        </button>
      </div>
    </div>

    <!-- Lower Zone: Usage / Consumer Plane (Arbitrary Terminal Switching) -->
    <div class="roaming-zone">
      <div class="roaming-zone-head">
        <span>最终使用终端（消费面 · 随时任意切换）</span>
        <span style="font-weight: 500; font-size: 11px">与底层 AP 独立</span>
      </div>

      <div class="consumer-summary">{{ consumerSummary }}</div>

      <div class="consumer-pills">
        <button
          v-for="node in store.onlineNodes"
          :key="node.node_id"
          type="button"
          class="consumer-pill"
          :class="{
            'is-selected': boundNodeIDs.has(node.node_id) && activeMode === 'EXCLUSIVE',
            'is-selected-mirror': boundNodeIDs.has(node.node_id) && activeMode === 'MIRROR'
          }"
          :disabled="busy"
          @click="onToggleConsumer(node.node_id)"
        >
          <span
            v-if="boundNodeIDs.has(node.node_id)"
            class="ap-dot"
            :class="activeMode === 'MIRROR' ? 'active' : 'standby'"
          />
          <span>{{ node.name }}</span>
          <span v-if="node.node_id === device.active_ap_node_id" class="consumer-tag">本机</span>
          <span v-else class="consumer-tag">{{ node.os_type }}</span>
        </button>

        <button
          type="button"
          class="consumer-pill is-release"
          :disabled="busy || device.consumer_bindings.length === 0"
          @click="onReleaseAll"
        >
          释放
        </button>
      </div>

      <div style="display: flex; align-items: center; gap: 10px; flex-wrap: wrap">
        <span class="field-label">使用模式：</span>
        <div class="segmented">
          <button
            type="button"
            :class="{ 'active-mirror': activeMode === 'MIRROR' }"
            :disabled="busy"
            @click="onSetMode('MIRROR')"
          >
            复制 · 多端生效
          </button>
          <button
            type="button"
            :class="{ 'active-exclusive': activeMode === 'EXCLUSIVE' }"
            :disabled="busy"
            @click="onSetMode('EXCLUSIVE')"
          >
            独占 · 仅此终端
          </button>
        </div>
      </div>
    </div>
  </article>
</template>
