<script setup lang="ts">
import { computed, ref } from 'vue'
import { antportApi } from '@/api/client'
import RoamingDeviceCard from '@/components/RoamingDeviceCard.vue'
import type { RoamingTrack } from '@/api/types'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

const trackFilter = ref<'all' | RoamingTrack>('all')
const showAddPanel = ref(false)
const formMsg = ref('')
const formErr = ref('')

const form = ref({
  device_mac: '',
  name: '',
  category: 'keyboard',
  track: 'ble_identity_clone' as RoamingTrack,
  simulated: true,
  multipoint: false,
  selectedAPIDs: [] as string[]
})

const filteredDevices = computed(() => {
  if (trackFilter.value === 'all') return store.roamingDevices
  return store.roamingDevices.filter((d) => d.roaming_track === trackFilter.value)
})

const bleCount = computed(
  () => store.roamingDevices.filter((d) => d.roaming_track === 'ble_identity_clone').length
)
const classicCount = computed(
  () => store.roamingDevices.filter((d) => d.roaming_track === 'classic_multi_pair').length
)
const consumingCount = computed(
  () => store.roamingDevices.filter((d) => (d.consumer_bindings ?? []).length > 0).length
)

const identityModeLabel = computed(() => {
  const mode = store.roamingConfig?.ble_policy?.resolved_mode
  if (mode === 'anchor_public_clone') return '混合兼容模式 (anchor_public_clone)'
  return '最优全可控模式 (static_random_optimal)'
})

function toggleAP(nodeId: string): void {
  const idx = form.value.selectedAPIDs.indexOf(nodeId)
  if (idx >= 0) form.value.selectedAPIDs.splice(idx, 1)
  else form.value.selectedAPIDs.push(nodeId)
}

function applyPreset(preset: 'v99' | 'mx3' | 'xm5'): void {
  formErr.value = ''
  formMsg.value = ''
  if (preset === 'v99') {
    form.value = {
      device_mac: 'F4:EE:25:4E:46:6D',
      name: 'V99 5.0 蓝牙键盘',
      category: 'keyboard',
      track: 'ble_identity_clone',
      simulated: true,
      multipoint: false,
      selectedAPIDs: store.nodes.map((n) => n.node_id)
    }
  } else if (preset === 'mx3') {
    form.value = {
      device_mac: 'D9:18:4C:72:A1:03',
      name: 'MX Master 3 鼠标',
      category: 'mouse',
      track: 'ble_identity_clone',
      simulated: true,
      multipoint: false,
      selectedAPIDs: store.nodes.map((n) => n.node_id)
    }
  } else {
    form.value = {
      device_mac: '88:C9:E8:31:5B:9F',
      name: 'WH-1000XM5 降噪耳机',
      category: 'headphone',
      track: 'classic_multi_pair',
      simulated: true,
      multipoint: true,
      selectedAPIDs: store.nodes.map((n) => n.node_id)
    }
  }
}

async function submitOnboard(): Promise<void> {
  formErr.value = ''
  formMsg.value = ''
  if (!form.value.device_mac.trim()) {
    formErr.value = '请填写设备蓝牙 MAC 地址'
    return
  }
  try {
    const dev = await antportApi.onboardRoamingDevice({
      device_mac: form.value.device_mac.trim(),
      name: form.value.name.trim(),
      category: form.value.category,
      track: form.value.track,
      ap_node_ids: form.value.selectedAPIDs.length > 0 ? form.value.selectedAPIDs : undefined,
      capabilities: {
        multipoint: form.value.multipoint,
        dual_mode_ble_adv: form.value.track === 'classic_multi_pair'
      },
      simulated: form.value.simulated
    })
    store.upsertRoamingDeviceLocal(dev)
    await store.refreshAll()
    formMsg.value = `已加入漫游设备池：${dev.name}（已从各节点常规列表中去重）`
    showAddPanel.value = false
  } catch (e) {
    formErr.value = e instanceof Error ? e.message : String(e)
  }
}

function onRemoved(): void {
  formMsg.value = '已移出漫游设备池；若为真实外设，将自动恢复显示在对应终端卡片下。'
}
</script>

<template>
  <section>
    <div style="display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; margin-bottom: 14px">
      <div>
        <h1 class="page-title">漫游设备</h1>
        <p class="page-sub" style="margin-bottom: 0">
          独立于单个终端的集群级蓝牙外设：上半区管理支持漫游的 AP 接入面，下半区随时任意切换最终使用终端。
        </p>
      </div>
      <button class="btn btn-primary" @click="showAddPanel = !showAddPanel">
        {{ showAddPanel ? '收起面板' : '+ 添加 / 模拟漫游设备' }}
      </button>
    </div>

    <!-- KPI Strip -->
    <div class="grid-kpi">
      <div class="card kpi-card">
        <div class="kpi-label">漫游设备总数</div>
        <div class="kpi-value">{{ store.roamingDevices.length }}</div>
      </div>
      <div class="card kpi-card">
        <div class="kpi-label">BLE 伪装轨道</div>
        <div class="kpi-value" style="color: var(--accent)">{{ bleCount }}</div>
      </div>
      <div class="card kpi-card">
        <div class="kpi-label">经典多配轨道</div>
        <div class="kpi-value" style="color: var(--ok)">{{ classicCount }}</div>
      </div>
      <div class="card kpi-card">
        <div class="kpi-label">正在被终端使用</div>
        <div class="kpi-value">{{ consumingCount }}</div>
      </div>
    </div>

    <!-- Cluster Identity Strip -->
    <div v-if="store.roamingConfig" class="identity-strip">
      <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap">
        <span class="badge badge-accent">集群身份</span>
        <strong>{{ identityModeLabel }}</strong>
        <span class="mono" style="color: var(--text-muted)">
          {{ store.roamingConfig.ble_policy.cluster_ble_addr }} ({{ store.roamingConfig.ble_policy.addr_type }})
        </span>
      </div>
      <RouterLink to="/settings" style="color: var(--accent); font-weight: 500">策略设置 →</RouterLink>
    </div>

    <div v-if="formErr" class="error-banner">{{ formErr }}</div>
    <div v-if="formMsg" class="notice-ok">{{ formMsg }}</div>

    <!-- Inline Add / Simulate Panel -->
    <div v-if="showAddPanel" class="card" style="margin-bottom: 14px">
      <div class="section-title">
        <span>添加 / 模拟漫游蓝牙设备</span>
      </div>

      <div class="field-label" style="margin-bottom: 6px">一键填入演示预设（M3.1 验收测试）</div>
      <div class="preset-row">
        <button type="button" class="btn btn-sm" @click="applyPreset('v99')">V99 5.0 蓝牙键盘 (BLE)</button>
        <button type="button" class="btn btn-sm" @click="applyPreset('mx3')">MX Master 3 鼠标 (BLE)</button>
        <button type="button" class="btn btn-sm" @click="applyPreset('xm5')">WH-1000XM5 耳机 (经典多配)</button>
      </div>

      <div class="form-grid" style="margin-bottom: 12px">
        <div class="field">
          <label class="field-label">蓝牙 MAC 地址</label>
          <input v-model="form.device_mac" class="input mono" placeholder="F4:EE:25:4E:46:6D" />
        </div>
        <div class="field">
          <label class="field-label">设备名称</label>
          <input v-model="form.name" class="input" placeholder="如：V99 5.0 蓝牙键盘" />
        </div>
        <div class="field">
          <label class="field-label">设备类别</label>
          <select v-model="form.category" class="select">
            <option value="keyboard">键盘 (keyboard)</option>
            <option value="mouse">鼠标 (mouse)</option>
            <option value="combo">键鼠套装 (combo)</option>
            <option value="hid">其他 HID (hid)</option>
            <option value="headphone">耳机 (headphone)</option>
            <option value="speaker">音箱 (speaker)</option>
            <option value="headset">耳麦 (headset)</option>
          </select>
        </div>
        <div class="field">
          <label class="field-label">漫游轨道</label>
          <select v-model="form.track" class="select">
            <option value="ble_identity_clone">轨道 A · BLE 伪装认证漫游</option>
            <option value="classic_multi_pair">轨道 B · 经典蓝牙多配对调度</option>
          </select>
        </div>
      </div>

      <div class="field" style="margin-bottom: 12px">
        <label class="field-label">支持该设备漫游的 AP 节点（不选则默认包含全部节点）</label>
        <div v-if="store.nodes.length === 0" style="font-size: 12px; color: var(--text-muted)">
          当前无已注册终端；也可先添加漫游设备。
        </div>
        <div v-else class="consumer-pills" style="margin-bottom: 0">
          <button
            v-for="n in store.nodes"
            :key="n.node_id"
            type="button"
            class="consumer-pill"
            :class="{ 'is-selected': form.selectedAPIDs.includes(n.node_id) }"
            @click="toggleAP(n.node_id)"
          >
            <span>{{ n.name }}</span>
            <span class="consumer-tag">{{ n.os_type }}</span>
          </button>
        </div>
      </div>

      <div style="display: flex; gap: 16px; flex-wrap: wrap; margin-bottom: 12px; font-size: 13px">
        <label style="display: inline-flex; align-items: center; gap: 6px; cursor: pointer">
          <input v-model="form.simulated" type="checkbox" />
          模拟设备（预置信号强度用于验证 AP 切换与终端切换，不操作真实蓝牙）
        </label>
        <label v-if="form.track === 'classic_multi_pair'" style="display: inline-flex; align-items: center; gap: 6px; cursor: pointer">
          <input v-model="form.multipoint" type="checkbox" />
          支持 Multipoint 双连待机
        </label>
      </div>

      <button class="btn btn-primary btn-block" @click="submitOnboard">加入漫游设备池</button>
    </div>

    <!-- Filter Tabs -->
    <div class="segmented" style="margin-bottom: 14px; max-width: 360px">
      <button :class="{ active: trackFilter === 'all' }" @click="trackFilter = 'all'">
        全部 ({{ store.roamingDevices.length }})
      </button>
      <button :class="{ active: trackFilter === 'ble_identity_clone' }" @click="trackFilter = 'ble_identity_clone'">
        BLE 键鼠 ({{ bleCount }})
      </button>
      <button :class="{ active: trackFilter === 'classic_multi_pair' }" @click="trackFilter = 'classic_multi_pair'">
        经典音频 ({{ classicCount }})
      </button>
    </div>

    <!-- Empty State -->
    <div v-if="filteredDevices.length === 0" class="card empty-state">
      <div style="margin-bottom: 10px">暂无纳入漫游池的蓝牙设备。</div>
      <div style="font-size: 12px">
        你可以点击上方 <strong>「+ 添加 / 模拟漫游设备」</strong> 快速体验，或前往
        <RouterLink to="/nodes" style="color: var(--accent)">终端与外设</RouterLink>
        将已连接的蓝牙外设一键「升级为漫游」。
      </div>
    </div>

    <!-- Standalone Roaming Device Cards -->
    <div v-else class="roaming-grid">
      <RoamingDeviceCard
        v-for="dev in filteredDevices"
        :key="dev.device_id"
        :device="dev"
        @removed="onRemoved"
      />
    </div>
  </section>
</template>
