<script setup lang="ts">
import { reactive, ref } from 'vue'
import { antportApi } from '@/api/client'
import type { AgentNodeDTO, AudioDeviceDTO, BTDeviceDTO, ShareMode } from '@/api/types'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

const filterTab = ref<'all' | 'bt' | 'audio'>('all')
const targetNode = reactive<Record<string, string>>({})
const shareMode = reactive<Record<string, ShareMode>>({})
const idAddr = reactive<Record<string, string>>({})
const idType = reactive<Record<string, 'random' | 'public'>>({})
const idBusy = reactive<Record<string, boolean>>({})
const statusMsg = ref('')
const errMsg = ref('')

const btCategoryLabels: Record<BTDeviceDTO['category'], string> = {
  keyboard: '蓝牙键盘',
  mouse: '蓝牙鼠标',
  combo: '蓝牙键鼠',
  hid: '蓝牙 HID',
  audio: '蓝牙音频',
  ble: 'BLE 设备',
  other: '其他蓝牙'
}

const audioCategoryLabels: Record<AudioDeviceDTO['category'], string> = {
  speaker: '扬声器',
  headphone: '耳机',
  headset: '耳麦',
  microphone: '麦克风'
}

const transportLabels: Record<string, string> = {
  BLUETOOTH: '蓝牙',
  USB: 'USB',
  SPDIF: 'S/PDIF 同轴',
  HDMI: 'HDMI/DP',
  ANALOG: '模拟接口',
  VIRTUAL: '虚拟'
}

function getMode(epId: string): ShareMode {
  return shareMode[epId] ?? 'MIRROR'
}

function setMode(epId: string, mode: ShareMode): void {
  shareMode[epId] = mode
}

function activeUsersOf(epId: string) {
  return store.routes
    .filter((r) => (r.source_ref === epId || r.sink_ref === epId) && (r.status === 'ACTIVE' || r.status === 'PENDING'))
    .map((r) => {
      const peerEp = r.source_ref === epId ? r.sink_ref : r.source_ref
      const nid = peerEp.split('/')[0]
      const node = store.nodes.find((n) => n.node_id === nid)
      return {
        route_id: r.route_id,
        name: node?.name ?? nid,
        mode: r.share_mode
      }
    })
}

async function attachDevice(epId: string | undefined, devName: string): Promise<void> {
  statusMsg.value = ''
  errMsg.value = ''
  if (!epId) return
  const tid = targetNode[epId]
  if (!tid) {
    errMsg.value = '请先选择要使用该设备的终端'
    return
  }
  const mode = getMode(epId)
  try {
    await antportApi.createRoute({
      source_ref: epId,
      target_node_id: tid,
      share_mode: mode
    })
    await store.refreshAll()
    const tName = store.nodes.find((n) => n.node_id === tid)?.name ?? tid
    statusMsg.value = `已让「${tName}」以${mode === 'MIRROR' ? '复制' : '独占'}模式使用「${devName}」`
  } catch (e) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function detachRoute(routeId: number): Promise<void> {
  await antportApi.deleteRoute(routeId)
  await store.refreshAll()
}

async function removeNode(nodeId: string): Promise<void> {
  await antportApi.deleteNode(nodeId)
  await store.refreshAll()
}

function getIdentityType(n: AgentNodeDTO): 'random' | 'public' {
  if (idType[n.node_id]) return idType[n.node_id]
  if (n.bt_adapter?.can_set_static_addr) return 'random'
  if (n.bt_adapter?.can_set_public_addr) return 'public'
  return 'random'
}

function setIdentityType(nodeId: string, t: 'random' | 'public'): void {
  idType[nodeId] = t
}

function getIdentityAddr(n: AgentNodeDTO): string {
  return idAddr[n.node_id] ?? store.roamingConfig?.ble_policy?.cluster_ble_addr ?? ''
}

async function fillRandomStaticAddr(nodeId: string): Promise<void> {
  const res = await antportApi.generateStaticAddr()
  idType[nodeId] = 'random'
  idAddr[nodeId] = res.addr
}

function fillClusterAddr(n: AgentNodeDTO): void {
  const cfg = store.roamingConfig?.ble_policy
  if (!cfg) return
  idType[n.node_id] = cfg.addr_type
  idAddr[n.node_id] = cfg.cluster_ble_addr
}

async function applyBTIdentity(n: AgentNodeDTO): Promise<void> {
  statusMsg.value = ''
  errMsg.value = ''
  const addrType = getIdentityType(n)
  const addr = getIdentityAddr(n).trim()
  if (!addr) {
    errMsg.value = '请输入要下发的蓝牙地址'
    return
  }
  idBusy[n.node_id] = true
  try {
    await antportApi.setNodeBTIdentity(n.node_id, {
      controller_index: n.bt_adapter?.controller_index ?? 0,
      addr,
      addr_type: addrType
    })
    statusMsg.value = `已向「${n.name}」下发 ${addrType === 'random' ? 'BLE Static Random' : 'Public'} 地址修改指令：${addr}`
    await store.refreshAll()
  } catch (e) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  } finally {
    idBusy[n.node_id] = false
  }
}

async function promoteToRoaming(dev: BTDeviceDTO, ownerNodeId: string): Promise<void> {
  statusMsg.value = ''
  errMsg.value = ''
  const isAudio = dev.category === 'audio'
  try {
    await antportApi.onboardRoamingDevice({
      device_mac: dev.mac,
      name: dev.name,
      category: isAudio ? 'headphone' : dev.category === 'hid' ? 'keyboard' : dev.category,
      track: isAudio ? 'classic_multi_pair' : 'ble_identity_clone',
      active_ap_node_id: ownerNodeId,
      ap_node_ids: store.nodes.map((n) => n.node_id),
      simulated: false
    })
    await store.refreshAll()
    statusMsg.value = `已将「${dev.name}」升级为独立漫游设备，请前往「漫游设备」视图管理。`
  } catch (e) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}
</script>

<template>
  <section>
    <h1 class="page-title">终端与外设</h1>
    <p class="page-sub">自动识别蓝牙外设及全部音频设备（蓝牙 / USB / 同轴 / HDMI / 模拟）。</p>

    <div class="segmented" style="margin-bottom: 14px; max-width: 320px">
      <button :class="{ active: filterTab === 'all' }" @click="filterTab = 'all'">全部</button>
      <button :class="{ active: filterTab === 'bt' }" @click="filterTab = 'bt'">蓝牙外设</button>
      <button :class="{ active: filterTab === 'audio' }" @click="filterTab = 'audio'">音频设备</button>
    </div>

    <div v-if="errMsg" class="error-banner">{{ errMsg }}</div>
    <div v-if="statusMsg" class="notice-ok" style="display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap">
      <span>{{ statusMsg }}</span>
      <RouterLink to="/roaming" style="color: #bbf7d0; font-weight: 600; text-decoration: underline">前往漫游设备 →</RouterLink>
    </div>

    <div v-if="store.nodes.length === 0" class="card empty-state">暂无已注册终端。</div>

    <div class="grid-cards">
      <div v-for="n in store.nodes" :key="n.node_id" class="card">
        <div style="display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; margin-bottom: 10px">
          <div style="min-width: 0">
            <strong style="font-size: 16px">{{ n.name }}</strong>
            <div class="mono" style="color: var(--text-muted); font-size: 11px; word-break: break-all">{{ n.node_id }}</div>
          </div>
          <span class="badge" :class="n.status === 'ONLINE' ? 'badge-ok' : 'badge-off'">{{ n.status }}</span>
        </div>

        <div style="display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 10px">
          <span class="badge badge-accent">{{ n.os_type }}</span>
          <span class="badge badge-off">{{ n.location_tag || 'Default' }}</span>
          <span v-if="n.ctrl_rtt_us" class="badge badge-off">{{ (n.ctrl_rtt_us / 1000).toFixed(2) }} ms</span>
        </div>

        <div class="mono" style="font-size: 11px; color: var(--text-muted); margin-bottom: 12px; word-break: break-all">
          {{ (n.data_plane_addrs ?? []).join(' · ') || '-' }}
        </div>

        <!-- Bluetooth Adapter Identity & Modification Capabilities (M3.2) -->
        <div class="sub-card" style="margin-bottom: 12px">
          <div style="display: flex; justify-content: space-between; align-items: center; gap: 6px; flex-wrap: wrap; margin-bottom: 6px">
            <span class="field-label" style="font-weight: 600">蓝牙适配器与地址修改能力</span>
            <span
              v-if="n.bt_adapter?.last_identity_status"
              class="badge"
              :class="n.bt_adapter.last_identity_status === 'OK' ? 'badge-ok' : n.bt_adapter.last_identity_status === 'APPLYING' ? 'badge-accent' : 'badge-warn'"
            >
              {{ n.bt_adapter.last_identity_status === 'OK' ? '地址已生效' : n.bt_adapter.last_identity_status === 'APPLYING' ? '下发中...' : '修改失败' }}
            </span>
          </div>

          <div v-if="!n.bt_adapter" style="font-size: 12px; color: var(--text-muted)">
            尚未收到适配器能力上报（请升级该节点 ant-agent 至 M3.2）
          </div>

          <template v-else>
            <div style="display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 6px">
              <span class="badge" :class="n.bt_adapter.can_set_static_addr ? 'badge-ok' : 'badge-off'">
                Static Random：{{ n.bt_adapter.can_set_static_addr ? '支持' : '不支持' }}
              </span>
              <span class="badge" :class="n.bt_adapter.can_set_public_addr ? 'badge-ok' : 'badge-off'">
                Public 地址：{{ n.bt_adapter.can_set_public_addr ? (n.bt_adapter.public_addr_method === 'vhci_proxy' ? '支持 (VHCI 代理)' : '支持 (原生)') : '不支持' }}
              </span>
              <span v-if="n.bt_adapter.proxy_active" class="badge badge-accent">
                代理运行中 hci{{ n.bt_adapter.physical_index ?? 0 }} → hci{{ n.bt_adapter.virtual_index ?? 1 }}<template v-if="n.bt_adapter.vendor_opcode"> ({{ n.bt_adapter.vendor_opcode }})</template>
              </span>
              <span v-else-if="n.bt_adapter.proxy_available && n.bt_adapter.vendor_opcode" class="badge badge-off">
                {{ n.bt_adapter.vendor_opcode }}
              </span>
              <span v-if="n.bt_adapter.available" class="badge badge-accent">
                当前：{{ n.bt_adapter.active_addr_type || 'public' }}
              </span>
            </div>

            <div v-if="n.bt_adapter.available" class="mono" style="font-size: 11px; color: var(--text-muted); margin-bottom: 6px; word-break: break-all">
              {{ n.bt_adapter.controller_name || 'hci' + n.bt_adapter.controller_index }}
              · 当前 {{ n.bt_adapter.active_bd_addr || '-' }}
              <template v-if="n.bt_adapter.native_bd_addr && n.bt_adapter.native_bd_addr !== n.bt_adapter.active_bd_addr">
                · 出厂 {{ n.bt_adapter.native_bd_addr }}
              </template>
            </div>

            <div v-if="n.bt_adapter.reason" style="font-size: 11px; color: var(--text-muted); margin-bottom: 6px; line-height: 1.45">
              {{ n.bt_adapter.reason }}
            </div>
            <div v-if="n.bt_adapter.last_identity_error" style="font-size: 11px; color: #fca5a5; margin-bottom: 6px; line-height: 1.45">
              最近错误：{{ n.bt_adapter.last_identity_error }}
            </div>

            <div
              v-if="n.status === 'ONLINE' && (n.bt_adapter.can_set_static_addr || n.bt_adapter.can_set_public_addr)"
              style="display: flex; flex-direction: column; gap: 8px; margin-top: 8px; padding-top: 8px; border-top: 1px solid var(--border)"
            >
              <div class="segmented">
                <button
                  type="button"
                  :disabled="!n.bt_adapter.can_set_static_addr"
                  :class="{ active: getIdentityType(n) === 'random' }"
                  @click="setIdentityType(n.node_id, 'random')"
                >
                  Static Random
                </button>
                <button
                  type="button"
                  :disabled="!n.bt_adapter.can_set_public_addr"
                  :class="{ active: getIdentityType(n) === 'public' }"
                  @click="setIdentityType(n.node_id, 'public')"
                >
                  Public 地址
                </button>
              </div>
              <div style="display: flex; gap: 6px; flex-wrap: wrap">
                <input
                  :value="getIdentityAddr(n)"
                  class="input mono"
                  style="flex: 1; min-width: 155px"
                  placeholder="C2:4A:7E:91:3B:05"
                  @input="idAddr[n.node_id] = ($event.target as HTMLInputElement).value"
                />
                <button
                  v-if="getIdentityType(n) === 'random'"
                  type="button"
                  class="btn btn-sm"
                  @click="fillRandomStaticAddr(n.node_id)"
                >
                  随机
                </button>
                <button type="button" class="btn btn-sm" @click="fillClusterAddr(n)">集群地址</button>
                <button
                  type="button"
                  class="btn btn-primary btn-sm"
                  :disabled="idBusy[n.node_id]"
                  @click="applyBTIdentity(n)"
                >
                  {{ idBusy[n.node_id] ? '下发中...' : '下发修改' }}
                </button>
              </div>
            </div>
          </template>
        </div>

        <!-- Bluetooth Devices -->
        <div v-if="filterTab !== 'audio'" style="border-top: 1px solid var(--border); padding-top: 12px; margin-bottom: 12px">
          <div class="field-label" style="margin-bottom: 8px">
            已连接蓝牙设备 ({{ (n.bluetooth_devices ?? []).length }})
          </div>
          <div v-if="(n.bluetooth_devices ?? []).length === 0" style="font-size: 12px; color: var(--text-muted); padding: 4px 0">
            未检测到已连接的蓝牙设备
          </div>

          <div v-for="dev in n.bluetooth_devices ?? []" :key="dev.mac" class="sub-card">
            <div style="display: flex; justify-content: space-between; align-items: flex-start; gap: 8px; margin-bottom: 8px">
              <div style="min-width: 0">
                <strong style="font-size: 14px">{{ dev.name }}</strong>
                <div class="mono" style="color: var(--text-muted); font-size: 11px">{{ dev.mac }}</div>
              </div>
              <div style="display: flex; gap: 6px; align-items: center; flex-wrap: wrap; justify-content: flex-end">
                <span class="badge badge-ok">{{ btCategoryLabels[dev.category] ?? dev.category }}</span>
                <button
                  class="btn btn-sm"
                  style="border-color: rgba(79, 140, 255, 0.5); color: #93c5fd"
                  @click="promoteToRoaming(dev, n.node_id)"
                >
                  升级为漫游
                </button>
              </div>
            </div>

            <div v-if="dev.endpoint_id && activeUsersOf(dev.endpoint_id).length > 0" style="display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 8px">
              <span
                v-for="u in activeUsersOf(dev.endpoint_id)"
                :key="u.route_id"
                class="badge"
                :class="u.mode === 'MIRROR' ? 'badge-ok' : 'badge-accent'"
                style="gap: 6px"
              >
                {{ u.name }} · {{ u.mode === 'MIRROR' ? '复制中' : '独占中' }}
                <button
                  style="background: none; border: none; color: inherit; cursor: pointer; padding: 0 2px; font-weight: 700"
                  aria-label="释放"
                  @click="detachRoute(u.route_id)"
                >
                  ×
                </button>
              </span>
            </div>

            <div v-if="dev.endpoint_id && ['keyboard', 'mouse', 'combo', 'hid'].includes(dev.category)" class="attach-controls">
              <select v-model="targetNode[dev.endpoint_id]" class="select">
                <option value="">选择使用终端...</option>
                <option
                  v-for="other in store.onlineNodes.filter((x) => x.node_id !== n.node_id)"
                  :key="other.node_id"
                  :value="other.node_id"
                >
                  {{ other.name }} ({{ other.os_type }})
                </option>
              </select>
              <div class="attach-controls-row">
                <div class="segmented">
                  <button :class="{ 'active-mirror': getMode(dev.endpoint_id) === 'MIRROR' }" @click="setMode(dev.endpoint_id!, 'MIRROR')">
                    复制
                  </button>
                  <button :class="{ 'active-exclusive': getMode(dev.endpoint_id) === 'EXCLUSIVE' }" @click="setMode(dev.endpoint_id!, 'EXCLUSIVE')">
                    独占
                  </button>
                </div>
                <button class="btn btn-primary" @click="attachDevice(dev.endpoint_id, dev.name)">使用</button>
              </div>
            </div>
          </div>
        </div>

        <!-- Audio Devices -->
        <div v-if="filterTab !== 'bt'" style="border-top: 1px solid var(--border); padding-top: 12px">
          <div class="field-label" style="margin-bottom: 8px">
            音频设备 ({{ (n.audio_devices ?? []).filter((a) => a.transport !== 'VIRTUAL').length }})
          </div>
          <div v-if="(n.audio_devices ?? []).filter((a) => a.transport !== 'VIRTUAL').length === 0" style="font-size: 12px; color: var(--text-muted); padding: 4px 0">
            未检测到硬件音频设备
          </div>

          <div v-for="aud in (n.audio_devices ?? []).filter((a) => a.transport !== 'VIRTUAL')" :key="aud.device_id + '-' + aud.role" class="sub-card">
            <div style="margin-bottom: 8px">
              <strong style="font-size: 14px; word-break: break-word">{{ aud.name }}</strong>
              <div style="display: flex; gap: 6px; flex-wrap: wrap; margin-top: 6px">
                <span class="badge badge-accent">{{ transportLabels[aud.transport] ?? aud.transport }}</span>
                <span class="badge" :class="aud.role === 'capture' ? 'badge-warn' : 'badge-ok'">
                  {{ audioCategoryLabels[aud.category] ?? aud.category }} · {{ aud.role === 'capture' ? '输入' : '输出' }}
                </span>
                <span v-if="aud.is_default" class="badge badge-off">默认</span>
              </div>
            </div>

            <div v-if="aud.endpoint_id && activeUsersOf(aud.endpoint_id).length > 0" style="display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 8px">
              <span
                v-for="u in activeUsersOf(aud.endpoint_id)"
                :key="u.route_id"
                class="badge"
                :class="u.mode === 'MIRROR' ? 'badge-ok' : 'badge-accent'"
                style="gap: 6px"
              >
                {{ u.name }} · {{ u.mode === 'MIRROR' ? '复制中' : '独占中' }}
                <button
                  style="background: none; border: none; color: inherit; cursor: pointer; padding: 0 2px; font-weight: 700"
                  aria-label="释放"
                  @click="detachRoute(u.route_id)"
                >
                  ×
                </button>
              </span>
            </div>

            <div v-if="aud.endpoint_id" class="attach-controls">
              <select v-model="targetNode[aud.endpoint_id]" class="select">
                <option value="">选择使用终端...</option>
                <option
                  v-for="other in store.onlineNodes.filter((x) => x.node_id !== n.node_id)"
                  :key="other.node_id"
                  :value="other.node_id"
                >
                  {{ other.name }} ({{ other.os_type }})
                </option>
              </select>
              <div class="attach-controls-row">
                <div class="segmented">
                  <button :class="{ 'active-mirror': getMode(aud.endpoint_id) === 'MIRROR' }" @click="setMode(aud.endpoint_id!, 'MIRROR')">
                    复制
                  </button>
                  <button :class="{ 'active-exclusive': getMode(aud.endpoint_id) === 'EXCLUSIVE' }" @click="setMode(aud.endpoint_id!, 'EXCLUSIVE')">
                    独占
                  </button>
                </div>
                <button class="btn btn-primary" @click="attachDevice(aud.endpoint_id, aud.name)">使用</button>
              </div>
            </div>
          </div>
        </div>

        <div v-if="n.status === 'OFFLINE'" style="margin-top: 12px">
          <button class="btn btn-danger btn-block" @click="removeNode(n.node_id)">移除离线节点</button>
        </div>
      </div>
    </div>
  </section>
</template>
