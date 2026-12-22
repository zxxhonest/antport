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
const showGenericFallback = ref(false)
const opMsg = ref('')
const opErr = ref('')

const newSlot = ref<HotkeySlotDTO>({
  slot: '1',
  hotkey: 'Ctrl+Alt+1',
  source_endpoint_id: '',
  target_endpoint_id: '',
  modifier_profile: 'RAW'
})

const availableDevices = computed(() => {
  const list: Array<{
    endpoint_id: string
    node_id: string
    node_name: string
    os_type: string
    name: string
    badge: string
    priority: number
  }> = []
  const transportMap: Record<string, string> = {
    AUDIO_BLUETOOTH: '蓝牙音频',
    AUDIO_USB: 'USB 音频',
    AUDIO_SPDIF: 'S/PDIF 同轴',
    AUDIO_HDMI: 'HDMI 音频',
    AUDIO_ANALOG: '模拟音频',
    AUDIO_VIRTUAL: '虚拟音频'
  }
  for (const n of store.nodes) {
    if (n.status !== 'ONLINE') continue
    if (targetNodeId.value && n.node_id === targetNodeId.value) continue
    for (const ep of n.endpoints ?? []) {
      if (ep.transport === 'AUDIO_LOOPBACK' || ep.transport === 'AUDIO_VIRTUAL') continue
      if (ep.media_type === 'HID' && ep.direction !== 'SOURCE') continue
      // Exclude devices managed in the standalone cluster roaming pool.
      if (store.roamingEndpointIDSet.has(ep.endpoint_id)) continue
      const epMac = ep.metadata?.mac?.trim().replace(/-/g, ':').toUpperCase()
      if (epMac && store.roamingMACSet.has(epMac)) continue
      const isBT = ep.transport === 'BT_HID' || ep.transport === 'BLE_GATT'
      const isAudio = ep.media_type === 'AUDIO'
      if (!isBT && !isAudio && !showGenericFallback.value) continue
      let badge = '本机全部键鼠'
      let priority = 0
      if (isBT) {
        badge = '蓝牙外设'
        priority = 3
      } else if (isAudio) {
        badge = `${transportMap[ep.transport] ?? '音频'} · ${ep.direction === 'SOURCE' ? '输入' : '输出'}`
        priority = 2
      }
      list.push({
        endpoint_id: ep.endpoint_id,
        node_id: n.node_id,
        node_name: n.name,
        os_type: n.os_type,
        name: ep.name,
        badge,
        priority
      })
    }
  }
  return list.sort((a, b) => b.priority - a.priority)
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
  return store.resolveDeviceName(epId)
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
  const roamDev = store.roamingRouteIDMap.get(r.route_id)
  if (roamDev) {
    const binding = roamDev.consumer_bindings.find((b) => b.route_id === r.route_id)
    await antportApi.assignRoamingConsumer(roamDev.device_id, {
      action: 'set_mode',
      consumer_node_id: binding?.consumer_node_id ?? '',
      share_mode: nextMode
    })
    await store.refreshAll()
    opMsg.value = `已切换漫游设备模式为${nextMode === 'MIRROR' ? '复制' : '独占'}`
    return
  }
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
    <h1 class="page-title">设备挂载</h1>
    <p class="page-sub">选择使用终端、共享模式与远端设备，底层连接与驱动自动完成。</p>

    <!-- Mount Form -->
    <div class="card" style="margin-bottom: 14px">
      <div class="section-title"><span>挂载远端设备</span></div>

      <div class="form-grid" style="margin-bottom: 12px">
        <div class="field">
          <label class="field-label">1. 使用终端</label>
          <select v-model="targetNodeId" class="select">
            <option value="">选择终端...</option>
            <option v-for="n in store.onlineNodes" :key="n.node_id" :value="n.node_id">
              {{ n.name }} ({{ n.os_type }})
            </option>
          </select>
        </div>

        <div class="field">
          <label class="field-label">2. 要使用的远端设备</label>
          <select v-model="selectedDevice" class="select">
            <option value="">选择设备...</option>
            <option v-for="d in availableDevices" :key="d.endpoint_id" :value="d.endpoint_id">
              {{ d.node_name }} · {{ d.name }} [{{ d.badge }}]
            </option>
          </select>
        </div>

        <div class="field">
          <label class="field-label">3. 使用模式</label>
          <div class="segmented" style="width: 100%">
            <button :class="{ 'active-mirror': selectedShareMode === 'MIRROR' }" @click="selectedShareMode = 'MIRROR'">
              复制 · 双端生效
            </button>
            <button :class="{ 'active-exclusive': selectedShareMode === 'EXCLUSIVE' }" @click="selectedShareMode = 'EXCLUSIVE'">
              独占 · 仅此终端
            </button>
          </div>
        </div>

        <div class="field">
          <label class="field-label">键位策略（可选）</label>
          <select v-model="selectedProfile" class="select">
            <option value="RAW">原始键位 (RAW)</option>
            <option value="MAC_SWAP_CMD_CTRL">Cmd ↔ Ctrl 互换</option>
          </select>
        </div>
      </div>

      <button class="btn btn-primary btn-block" @click="attachDevice">挂载使用</button>
      <label style="display: inline-flex; align-items: center; gap: 6px; margin-top: 10px; font-size: 12px; color: var(--text-muted); cursor: pointer">
        <input v-model="showGenericFallback" type="checkbox" />
        显示有线键鼠通用兜底选项
      </label>
      <div v-if="store.roamingDevices.length > 0" style="margin-top: 8px; font-size: 12px; color: var(--text-muted)">
        提示：已纳入漫游池的 {{ store.roamingDevices.length }} 台蓝牙设备不在上方节点绑定列表中显示，请前往
        <RouterLink to="/roaming" style="color: var(--accent)">漫游设备</RouterLink> 切换使用终端。
      </div>

      <div v-if="opErr" class="error-banner" style="margin-top: 12px; margin-bottom: 0">{{ opErr }}</div>
      <div v-if="opMsg" class="notice-ok" style="margin-top: 12px; margin-bottom: 0">{{ opMsg }}</div>
    </div>

    <!-- Active Attachments -->
    <div class="card" style="margin-bottom: 14px">
      <div class="section-title">
        <span>当前已挂载设备 ({{ store.routes.length }})</span>
      </div>

      <div v-if="store.routes.length === 0" class="empty-state">暂无挂载中的设备</div>

      <!-- Desktop Table -->
      <div v-else class="desktop-only">
        <table>
          <thead>
            <tr>
              <th>ID</th>
              <th>使用终端</th>
              <th>使用模式</th>
              <th>挂载设备（来源）</th>
              <th>状态 / 延迟</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in store.routes" :key="r.route_id">
              <td class="mono">#{{ r.route_id }}</td>
              <td>
                <strong>{{ resolveNodeByEp(r.sink_ref).name }}</strong>
                <span class="badge badge-off" style="margin-left: 6px">{{ resolveNodeByEp(r.sink_ref).os_type }}</span>
                <span class="badge" :class="r.media_type === 'AUDIO' ? 'badge-ok' : 'badge-off'" style="margin-left: 4px">
                  {{ r.media_type }}
                </span>
              </td>
              <td>
                <span class="badge" :class="r.share_mode === 'MIRROR' ? 'badge-ok' : 'badge-accent'">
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
                <button class="btn btn-sm" @click="toggleMode(r)">
                  切为{{ r.share_mode === 'MIRROR' ? '独占' : '复制' }}
                </button>
                <button class="btn btn-danger btn-sm" @click="detachRoute(r.route_id)">卸载释放</button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <!-- Mobile Card List -->
      <div v-if="store.routes.length > 0" class="mobile-only">
        <div v-for="r in store.routes" :key="'m-' + r.route_id" class="sub-card">
          <div class="route-card-head">
            <div style="display: flex; gap: 6px; align-items: center; flex-wrap: wrap">
              <span class="mono" style="color: var(--text-muted)">#{{ r.route_id }}</span>
              <span class="badge" :class="r.media_type === 'AUDIO' ? 'badge-ok' : 'badge-off'">{{ r.media_type }}</span>
              <span class="badge" :class="r.share_mode === 'MIRROR' ? 'badge-ok' : 'badge-accent'">
                {{ r.share_mode === 'MIRROR' ? '复制' : '独占' }}
              </span>
            </div>
            <span class="badge" :class="r.status === 'ACTIVE' ? 'badge-ok' : 'badge-warn'">
              {{ r.peer_rtt_us ? (r.peer_rtt_us / 1000).toFixed(2) + ' ms' : r.status }}
            </span>
          </div>

          <div class="route-card-flow">
            <div>
              <strong>{{ resolveDeviceName(r.source_ref) }}</strong>
              <span style="font-size: 11px; color: var(--text-muted); margin-left: 4px">
                ({{ resolveNodeByEp(r.source_ref).name }})
              </span>
            </div>
            <span style="color: var(--text-muted)">→</span>
            <strong>{{ resolveNodeByEp(r.sink_ref).name }}</strong>
          </div>

          <div class="route-card-actions">
            <button class="btn" @click="toggleMode(r)">
              切为{{ r.share_mode === 'MIRROR' ? '独占' : '复制' }}
            </button>
            <button class="btn btn-danger" @click="detachRoute(r.route_id)">卸载释放</button>
          </div>
        </div>
      </div>
    </div>

    <!-- Hotkey Slots -->
    <div class="card">
      <div class="section-title"><span>快捷切换槽位（可选）</span></div>
      <div class="form-grid" style="margin-bottom: 10px">
        <div class="form-row" style="flex-wrap: nowrap">
          <input v-model="newSlot.slot" class="input" style="width: 72px" placeholder="槽位" />
          <input v-model="newSlot.hotkey" class="input" style="flex: 1" placeholder="Ctrl+Alt+1" />
        </div>
        <select v-model="newSlot.target_endpoint_id" class="select">
          <option value="">选择目标终端...</option>
          <option v-for="ep in store.sinkEndpoints" :key="ep.endpoint_id" :value="ep.endpoint_id">
            {{ ep.nodeName }} ({{ ep.osType }})
          </option>
        </select>
      </div>
      <button class="btn btn-primary btn-block" style="margin-bottom: 12px" @click="addHotkeySlot">添加槽位</button>

      <div v-for="(s, idx) in store.hotkeys" :key="s.slot + '-' + idx" class="sub-card" style="display: flex; justify-content: space-between; align-items: center; gap: 10px">
        <div>
          <span class="badge badge-off" style="margin-right: 6px">槽位 {{ s.slot }}</span>
          <span class="mono">{{ s.hotkey }}</span>
          <div style="font-size: 12px; color: var(--text-muted); margin-top: 4px">
            → {{ resolveNodeByEp(s.target_endpoint_id).name }}
          </div>
        </div>
        <button class="btn btn-danger btn-sm" @click="removeHotkeySlot(idx)">移除</button>
      </div>
    </div>
  </section>
</template>
