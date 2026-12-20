<script setup lang="ts">
import { computed, ref } from 'vue'
import { antportApi } from '@/api/client'
import type { HotkeySlotDTO, ModifierProfile, RouteDTO, ShareMode } from '@/api/types'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

const targetNodeId = ref('')
const selectedDevice = ref('')
const selectedShareMode = ref<ShareMode>('MIRROR')
const selectedProfile = ref<ModifierProfile>('RAW')
const opMsg = ref('')
const opErr = ref('')

const newSlot = ref<HotkeySlotDTO>({
  slot: '1',
  hotkey: 'Ctrl+Alt+1',
  source_endpoint_id: '',
  target_endpoint_id: '',
  modifier_profile: 'RAW'
})

// Concrete attachable devices hosted by nodes OTHER than the selected target node.
const availableDevices = computed(() => {
  const list: Array<{
    endpoint_id: string
    node_id: string
    node_name: string
    os_type: string
    name: string
    badge: string
    is_bt: boolean
  }> = []
  for (const n of store.nodes) {
    if (n.status !== 'ONLINE') continue
    if (targetNodeId.value && n.node_id === targetNodeId.value) continue
    for (const ep of n.endpoints ?? []) {
      if (ep.direction !== 'SOURCE') continue
      const isBT = ep.transport === 'BT_HID' || ep.transport === 'BLE_GATT'
      list.push({
        endpoint_id: ep.endpoint_id,
        node_id: n.node_id,
        node_name: n.name,
        os_type: n.os_type,
        name: ep.name,
        badge: isBT ? '蓝牙设备' : '本机全部键鼠',
        is_bt: isBT
      })
    }
  }
  // Put real discovered Bluetooth devices before generic fallback entries.
  return list.sort((a, b) => Number(b.is_bt) - Number(a.is_bt))
})

function resolveNodeByEp(epId: string): { node_id: string; name: string; os_type: string } {
  const nodeId = epId.split('/')[0]
  const n = store.nodes.find((x) => x.node_id === nodeId)
  return {
    node_id: nodeId,
    name: n?.name ?? nodeId,
    os_type: n?.os_type ?? ''
  }
}

function resolveDeviceName(epId: string): string {
  for (const n of store.nodes) {
    const ep = (n.endpoints ?? []).find((e) => e.endpoint_id === epId)
    if (ep) return ep.name
  }
  return epId
}

async function attachDevice(): Promise<void> {
  opMsg.value = ''
  opErr.value = ''
  if (!targetNodeId.value || !selectedDevice.value) {
    opErr.value = '请选择使用终端和要挂载的设备'
    return
  }
  try {
    await antportApi.createRoute({
      source_ref: selectedDevice.value,
      target_node_id: targetNodeId.value,
      share_mode: selectedShareMode.value,
      modifier_profile: selectedProfile.value
    })
    await store.refreshAll()
    const targetName = store.nodes.find((n) => n.node_id === targetNodeId.value)?.name ?? targetNodeId.value
    const devName = resolveDeviceName(selectedDevice.value)
    opMsg.value = `已让「${targetName}」以${selectedShareMode.value === 'MIRROR' ? '复制' : '独占'}模式使用「${devName}」`
  } catch (e) {
    opErr.value = e instanceof Error ? e.message : String(e)
  }
}

async function toggleMode(r: RouteDTO): Promise<void> {
  const nextMode: ShareMode = r.share_mode === 'MIRROR' ? 'EXCLUSIVE' : 'MIRROR'
  const target = resolveNodeByEp(r.sink_ref)
  await antportApi.deleteRoute(r.route_id)
  await antportApi.createRoute({
    source_ref: r.source_ref,
    target_node_id: target.node_id,
    share_mode: nextMode,
    modifier_profile: r.modifier_profile
  })
  await store.refreshAll()
  opMsg.value = `已切换为${nextMode === 'MIRROR' ? '复制' : '独占'}模式`
}

async function detachRoute(routeId: number): Promise<void> {
  await antportApi.deleteRoute(routeId)
  await store.refreshAll()
  opMsg.value = '已卸载并释放设备'
}

async function addHotkeySlot(): Promise<void> {
  const next = [...store.hotkeys, { ...newSlot.value }]
  await antportApi.saveHotkeys(next)
  await store.refreshAll()
  opMsg.value = '热键配置已保存并广播至在线终端'
}

async function removeHotkeySlot(idx: number): Promise<void> {
  const next = store.hotkeys.filter((_, i) => i !== idx)
  await antportApi.saveHotkeys(next)
  await store.refreshAll()
}
</script>

<template>
  <section>
    <h1 class="page-title">设备挂载与共享</h1>
    <p class="page-sub">
      直接选择「在哪个终端上、以什么模式、使用哪台终端上的设备」——底层驱动接入由 AntPort 自动完成，无需手动映射虚拟设备。
    </p>

    <div class="card" style="margin-bottom: 18px">
      <strong style="display: block; margin-bottom: 12px">挂载远端设备</strong>
      <div class="form-row" style="gap: 10px">
        <span style="font-size: 13px; color: var(--text-muted)">在</span>
        <select v-model="targetNodeId" class="select" style="min-width: 190px">
          <option value="">选择使用终端...</option>
          <option v-for="n in store.onlineNodes" :key="n.node_id" :value="n.node_id">
            {{ n.name }} ({{ n.os_type }})
          </option>
        </select>
        <span style="font-size: 13px; color: var(--text-muted)">上以</span>
        <select v-model="selectedShareMode" class="select" style="min-width: 165px">
          <option value="MIRROR">复制（双端同时生效）</option>
          <option value="EXCLUSIVE">独占（仅该终端生效）</option>
        </select>
        <span style="font-size: 13px; color: var(--text-muted)">方式使用</span>
        <select v-model="selectedDevice" class="select" style="min-width: 260px">
          <option value="">选择设备...</option>
          <option v-for="d in availableDevices" :key="d.endpoint_id" :value="d.endpoint_id">
            {{ d.node_name }} · {{ d.name }} [{{ d.badge }}]
          </option>
        </select>
        <button class="btn btn-primary" @click="attachDevice">挂载使用</button>
      </div>

      <div class="form-row" style="margin-top: 10px; font-size: 12px; color: var(--text-muted)">
        <span>键位策略（可选）：</span>
        <select v-model="selectedProfile" class="select" style="font-size: 12px; padding: 4px 8px">
          <option value="RAW">原始键位 (RAW)</option>
          <option value="MAC_SWAP_CMD_CTRL">Cmd ↔ Ctrl 互换</option>
        </select>
      </div>

      <div v-if="opErr" style="margin-top: 10px; font-size: 12px; color: #fca5a5">{{ opErr }}</div>
      <div v-if="opMsg" style="margin-top: 10px; font-size: 12px; color: var(--ok)">{{ opMsg }}</div>
    </div>

    <div class="card" style="margin-bottom: 18px">
      <strong style="display: block; margin-bottom: 10px">当前已挂载设备</strong>
      <table>
        <thead>
          <tr>
            <th>ID</th>
            <th>使用终端</th>
            <th>使用模式</th>
            <th>挂载设备（来源）</th>
            <th>状态 / 直连延迟</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-if="store.routes.length === 0">
            <td colspan="6" style="text-align: center; color: var(--text-muted); padding: 24px">暂无挂载中的设备</td>
          </tr>
          <tr v-for="r in store.routes" :key="r.route_id">
            <td class="mono">#{{ r.route_id }}</td>
            <td>
              <strong>{{ resolveNodeByEp(r.sink_ref).name }}</strong>
              <span class="badge badge-off" style="margin-left: 6px">{{ resolveNodeByEp(r.sink_ref).os_type }}</span>
            </td>
            <td>
              <span class="badge" :class="r.share_mode === 'MIRROR' ? 'badge-accent' : 'badge-warn'">
                {{ r.share_mode === 'MIRROR' ? '复制 · 双端生效' : '独占 · 仅此终端' }}
              </span>
            </td>
            <td>
              <strong>{{ resolveDeviceName(r.source_ref) }}</strong>
              <span style="margin-left: 6px; font-size: 12px; color: var(--text-muted)">
                来自 {{ resolveNodeByEp(r.source_ref).name }}
              </span>
            </td>
            <td>
              <span class="badge" :class="r.status === 'ACTIVE' ? 'badge-ok' : 'badge-warn'">{{ r.status }}</span>
              <span v-if="r.peer_rtt_us" class="mono" style="margin-left: 6px; color: var(--text-muted)">
                {{ (r.peer_rtt_us / 1000).toFixed(2) }} ms
              </span>
            </td>
            <td class="row-actions">
              <button class="btn" @click="toggleMode(r)">
                切为{{ r.share_mode === 'MIRROR' ? '独占' : '复制' }}
              </button>
              <button class="btn btn-danger" @click="detachRoute(r.route_id)">卸载释放</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <div class="card">
      <strong style="display: block; margin-bottom: 10px">全局快捷切换槽位（可选）</strong>
      <div class="form-row" style="margin-bottom: 12px">
        <input v-model="newSlot.slot" class="input" style="width: 70px" placeholder="槽位" />
        <input v-model="newSlot.hotkey" class="input" style="width: 140px" placeholder="Ctrl+Alt+1" />
        <select v-model="newSlot.target_endpoint_id" class="select" style="min-width: 220px">
          <option value="">选择目标终端...</option>
          <option v-for="ep in store.sinkEndpoints" :key="ep.endpoint_id" :value="ep.endpoint_id">
            {{ ep.nodeName }} ({{ ep.osType }})
          </option>
        </select>
        <button class="btn btn-primary" @click="addHotkeySlot">添加槽位</button>
      </div>
      <table>
        <thead>
          <tr>
            <th>槽位</th>
            <th>快捷键</th>
            <th>目标终端</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="(s, idx) in store.hotkeys" :key="s.slot + '-' + idx">
            <td>{{ s.slot }}</td>
            <td class="mono">{{ s.hotkey }}</td>
            <td>{{ resolveNodeByEp(s.target_endpoint_id).name }}</td>
            <td><button class="btn btn-danger" @click="removeHotkeySlot(idx)">移除</button></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
