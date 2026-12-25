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
const showBonding = ref(false)
const bondingMsg = ref('')
const bondingErr = ref('')
const bondForm = ref({
  address_type: (props.device.ble_bonding_state?.addr_type === 'public' ? 'public' : 'random') as 'random' | 'public',
  ltk_hex: '',
  ediv: 0,
  erand: 0,
  irk_hex: '',
  authenticated: false
})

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

const idSourceBadge = computed(() => {
  switch (props.device.id_source) {
    case 'serial':
      return { label: '序列号锁定', cls: 'badge-ok', tip: `GATT 0x2A25 序列号: ${props.device.serial_number ?? ''}` }
    case 'pnp':
      return {
        label: `型号指纹 ${props.device.vendor_id ?? ''}:${props.device.product_id ?? ''}`,
        cls: 'badge-accent',
        tip: '重配换 MAC 时若旧地址离线将自动关联迁移'
      }
    default:
      return { label: 'MAC 标识', cls: 'badge-off', tip: '设备未提供序列号或 VID/PID，按 MAC 标识' }
  }
})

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

function resolveAPOS(ap: RoamingAPStateDTO): string {
  return ap.os_type ?? store.nodes.find((n) => n.node_id === ap.node_id)?.os_type ?? ''
}

function rssiBars(ap: RoamingAPStateDTO): { lit: number; cls: string; text: string; tip: string; showBars: boolean } {
  if (ap.has_rssi) {
    const dbm = ap.filtered_rssi_dbm ?? ap.rssi_dbm ?? -100
    if (dbm >= -60) return { lit: 4, cls: 'strong', text: `${dbm} dBm`, tip: '实时信号良好', showBars: true }
    if (dbm >= -72) return { lit: 3, cls: 'strong', text: `${dbm} dBm`, tip: '实时信号正常', showBars: true }
    if (dbm >= -82) return { lit: 2, cls: 'mid', text: `${dbm} dBm`, tip: '信号偏弱，接近漫游阈值', showBars: true }
    return { lit: 1, cls: 'weak', text: `${dbm} dBm`, tip: '信号很弱', showBars: true }
  }
  if (ap.has_gatt_quality) {
    const rtt = ap.gatt_rtt_ms ?? 0
    const loss = ap.gatt_loss_pct ?? 0
    const count = ap.gatt_probe_count ?? 0
    const rttText = rtt > 0 ? `${Math.round(rtt)}ms` : '--'
    const lossText = `${Number.isInteger(loss) ? loss : loss.toFixed(1)}%`
    const tip = `Windows GATT 实时探测：RTT ${rtt.toFixed(1)} ms，丢包率 ${loss.toFixed(1)}%（近 ${count} 次）`
    if (loss >= 100 || (rtt === 0 && loss > 0)) {
      return { lit: 1, cls: 'weak', text: `GATT 丢包 ${lossText}`, tip, showBars: true }
    }
    const text = `${rttText} · ${lossText}`
    if (loss === 0 && rtt <= 45) return { lit: 4, cls: 'strong', text, tip, showBars: true }
    if (loss <= 5 && rtt <= 90) return { lit: 3, cls: 'strong', text, tip, showBars: true }
    if (loss <= 15 && rtt <= 180) return { lit: 2, cls: 'mid', text, tip, showBars: true }
    return { lit: 1, cls: 'weak', text, tip, showBars: true }
  }
  const os = resolveAPOS(ap)
  if (!ap.online) return { lit: 0, cls: 'weak', text: '离线', tip: 'AP 节点离线', showBars: false }
  if (ap.node_id === props.device.pending_ap_node_id) {
    return { lit: 0, cls: 'mid', text: '接管中...', tip: '已向该 AP 下发自动回连指令', showBars: false }
  }
  if (ap.role === 'ACTIVE') {
    if (os === 'windows') {
      if (ap.gatt_probe_paused) {
        return {
          lit: 0,
          cls: 'weak',
          text: '省电休眠',
          tip: '超过活跃探测窗口无键鼠输入，已暂停 GATT 探测以便设备进入休眠；操作后自动恢复',
          showBars: false
        }
      }
      return { lit: 0, cls: 'mid', text: 'GATT 探测中', tip: '正在通过 Windows GATT 实测延迟与丢包率', showBars: false }
    }
    return { lit: 0, cls: 'mid', text: '测距中...', tip: '等待 Linux VHCI 代理返回首次 HCI_Read_RSSI 采样', showBars: false }
  }
  return { lit: 0, cls: 'weak', text: '待命', tip: 'BLE 外设连接主 AP 后停止广播，切换或预热扫描时采集 RSSI', showBars: false }
}

const bondingSyncBadge = computed(() => {
  const total = (props.device.supported_aps ?? []).length
  const synced = (props.device.supported_aps ?? []).filter((a) => a.key_synced).length
  if (props.device.bonding_sync_status === 'SYNCING') {
    return { label: '正在自动同步...', cls: 'badge-accent' }
  }
  if (total > 0 && synced === total) {
    return { label: `已同步 ${synced}/${total}`, cls: 'badge-ok' }
  }
  if (synced > 0) {
    return { label: `部分同步 ${synced}/${total}`, cls: 'badge-warn' }
  }
  if (props.device.bonding_sync_status === 'FAILED') {
    return { label: '同步未完成', cls: 'badge-warn' }
  }
  return { label: '待同步配对', cls: 'badge-off' }
})

const hasSyncedKey = computed(() => (props.device.supported_aps ?? []).some((a) => a.key_synced))

async function triggerAutoSync(): Promise<void> {
  bondingMsg.value = ''
  bondingErr.value = ''
  try {
    await antportApi.autoSyncRoamingBonding(props.device.device_id)
    bondingMsg.value = '已向当前连接 AP 发起自动读取并分发至所有 AP'
    await store.refreshAll()
  } catch (e) {
    bondingErr.value = e instanceof Error ? e.message : String(e)
  }
}

async function triggerPushCached(): Promise<void> {
  bondingMsg.value = ''
  bondingErr.value = ''
  try {
    await antportApi.pushCachedRoamingBonding(props.device.device_id)
    bondingMsg.value = '已将中枢加密库中的配对信息重新下发至所有在线 AP'
    await store.refreshAll()
  } catch (e) {
    bondingErr.value = e instanceof Error ? e.message : String(e)
  }
}

async function submitBonding(): Promise<void> {
  bondingMsg.value = ''
  bondingErr.value = ''
  const ltk = bondForm.value.ltk_hex.replace(/[\s:-]/g, '').toUpperCase()
  const irk = bondForm.value.irk_hex.replace(/[\s:-]/g, '').toUpperCase()
  if (ltk && ltk.length !== 32) {
    bondingErr.value = 'LTK 应为 32 位十六进制字符串（16 字节）'
    return
  }
  if (irk && irk.length !== 32) {
    bondingErr.value = 'IRK 应为 32 位十六进制字符串（16 字节）'
    return
  }
  if (!ltk && !irk) {
    bondingErr.value = '请至少填写 LTK 或 IRK'
    return
  }
  try {
    await antportApi.syncRoamingBonding(props.device.device_id, {
      device_mac: props.device.device_mac,
      cluster_mac: store.roamingConfig?.ble_policy?.cluster_ble_addr,
      address_type: bondForm.value.address_type,
      ltk_hex: ltk,
      ediv: Number(bondForm.value.ediv) || 0,
      erand: Number(bondForm.value.erand) || 0,
      key_size: 16,
      authenticated: bondForm.value.authenticated,
      irk_hex: irk
    })
    bondingMsg.value = '已加密保存并下发至所有在线 AP'
    await store.refreshAll()
  } catch (e) {
    bondingErr.value = e instanceof Error ? e.message : String(e)
  }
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
          <div class="mono" style="color: var(--text-muted); font-size: 11px; margin-top: 3px; display: flex; align-items: center; gap: 6px; flex-wrap: wrap">
            <span>ID: {{ device.device_id }}</span>
            <span class="badge" style="font-size: 10px; padding: 1px 6px" :class="idSourceBadge.cls" :title="idSourceBadge.tip">
              {{ idSourceBadge.label }}
            </span>
            <span :title="device.known_macs?.length ? '历史 MAC: ' + device.known_macs.join(', ') : ''">
              MAC: {{ device.device_mac }}
            </span>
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
      <div v-if="device.handover_hint" class="error-banner" style="margin: 0 0 8px; background: rgba(245, 158, 11, 0.12); border-color: rgba(245, 158, 11, 0.4); color: #fde68a">
        {{ device.handover_hint }}
      </div>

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
            <span style="display: inline-flex; align-items: center; gap: 4px" class="mono" :title="rssiBars(ap).tip">
              <span>{{ rssiBars(ap).text }}</span>
              <span v-if="rssiBars(ap).showBars" class="signal-bars" :class="rssiBars(ap).cls" aria-hidden="true">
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
      <div v-if="device.roaming_track === 'ble_identity_clone'" style="margin-top: 10px; padding-top: 10px; border-top: 1px solid var(--border)">
        <div style="display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap">
          <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap">
            <span class="field-label" style="font-weight: 600">多 AP 配对同步</span>
            <span class="badge" :class="bondingSyncBadge.cls">{{ bondingSyncBadge.label }}</span>
          </div>
          <div style="display: flex; gap: 6px; flex-wrap: wrap">
            <button type="button" class="btn btn-primary btn-sm" @click="triggerAutoSync">自动同步配对</button>
            <button
              v-if="hasSyncedKey"
              type="button"
              class="btn btn-sm"
              title="直接将中枢加密库中已保存的配对信息重新下发至所有在线 AP（无需源 AP 仍保留配对）"
              @click="triggerPushCached"
            >
              重推已存
            </button>
            <button type="button" class="btn btn-sm" @click="showBonding = !showBonding">
              {{ showBonding ? '收起高级' : '高级：手动' }}
            </button>
          </div>
        </div>
        <div
          v-if="device.bonding_sync_error"
          style="margin-top: 8px; font-size: 12px; line-height: 1.45; padding: 8px 10px; border-radius: 8px; background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(245, 158, 11, 0.35); color: #fde68a"
        >
          {{ device.bonding_sync_error }}
        </div>
        <div v-if="bondingErr && !showBonding" class="error-banner" style="margin: 8px 0 0">{{ bondingErr }}</div>
        <div v-if="bondingMsg && !showBonding" class="notice-ok" style="margin: 8px 0 0">{{ bondingMsg }}</div>
        <div v-if="showBonding" style="display: flex; flex-direction: column; gap: 8px; margin-top: 10px; padding-top: 10px; border-top: 1px dashed var(--border)">
          <div class="field-label">仅用于排障时手动填入；正常使用请点击上方「自动同步配对」。</div>
          <div class="form-grid">
            <div class="field">
              <label class="field-label">外设地址类型</label>
              <select v-model="bondForm.address_type" class="select">
                <option value="random">random（静态随机）</option>
                <option value="public">public（公共地址）</option>
              </select>
            </div>
            <div class="field">
              <label class="field-label">LTK（32 位大端 Hex）</label>
              <input v-model="bondForm.ltk_hex" class="input mono" placeholder="00112233...CCDDEEFF" />
            </div>
            <div class="field">
              <label class="field-label">EDIV / ERand（Legacy 可选）</label>
              <div style="display: flex; gap: 6px">
                <input v-model.number="bondForm.ediv" type="number" class="input" style="width: 90px" placeholder="EDIV" />
                <input v-model.number="bondForm.erand" type="number" class="input" style="flex: 1" placeholder="ERand" />
              </div>
            </div>
            <div class="field">
              <label class="field-label">IRK（可选，32 位大端 Hex）</label>
              <input v-model="bondForm.irk_hex" class="input mono" placeholder="FFEEDDCC...33221100" />
            </div>
          </div>
          <div v-if="bondingErr" class="error-banner" style="margin: 0">{{ bondingErr }}</div>
          <div v-if="bondingMsg" class="notice-ok" style="margin: 0">{{ bondingMsg }}</div>
          <button type="button" class="btn btn-sm" @click="submitBonding">加密保存并分发至所有 AP</button>
        </div>
      </div>
    </div>
  </article>
</template>
