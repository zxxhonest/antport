<script setup lang="ts">
import { ref } from 'vue'
import { antportApi } from '@/api/client'
import type { HotkeySlotDTO, ModifierProfile } from '@/api/types'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

const selectedSource = ref('')
const selectedSink = ref('')
const selectedProfile = ref<ModifierProfile>('RAW')
const opMsg = ref('')

const newSlot = ref<HotkeySlotDTO>({
  slot: '1',
  hotkey: 'Ctrl+Alt+1',
  source_endpoint_id: '',
  target_endpoint_id: '',
  modifier_profile: 'RAW'
})

async function createRoute(): Promise<void> {
  if (!selectedSource.value || !selectedSink.value) return
  opMsg.value = ''
  await antportApi.createRoute({
    source_ref: selectedSource.value,
    sink_ref: selectedSink.value,
    modifier_profile: selectedProfile.value
  })
  await store.refreshAll()
  opMsg.value = '路由已创建并下发 A2A 直连指令'
}

async function releaseSource(sourceEndpointId: string): Promise<void> {
  await antportApi.switchRoute({
    source_endpoint_id: sourceEndpointId,
    target_sink_endpoint_id: 'LOCAL'
  })
  await store.refreshAll()
  opMsg.value = '已归还本机控制权并触发防卡键释放'
}

async function deleteRoute(routeId: number): Promise<void> {
  await antportApi.deleteRoute(routeId)
  await store.refreshAll()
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
    <h1 class="page-title">动态路由与热键切换</h1>
    <p class="page-sub">在 Linux / Windows / macOS 任意终端之间建立 Agent-to-Agent 直连键鼠通道。</p>

    <div class="card" style="margin-bottom: 18px">
      <strong style="display: block; margin-bottom: 10px">新建 / 切换直连路由</strong>
      <div class="form-row">
        <select v-model="selectedSource" class="select" style="min-width: 240px">
          <option value="">选择输入源 (Worker Source)</option>
          <option v-for="ep in store.sourceEndpoints" :key="ep.endpoint_id" :value="ep.endpoint_id">
            {{ ep.nodeName }} ({{ ep.osType }}) · {{ ep.name }}
          </option>
        </select>
        <span>→</span>
        <select v-model="selectedSink" class="select" style="min-width: 240px">
          <option value="">选择目标端 (Client Sink)</option>
          <option v-for="ep in store.sinkEndpoints" :key="ep.endpoint_id" :value="ep.endpoint_id">
            {{ ep.nodeName }} ({{ ep.osType }}) · {{ ep.name }}
          </option>
        </select>
        <select v-model="selectedProfile" class="select">
          <option value="RAW">RAW (原始键位)</option>
          <option value="MAC_SWAP_CMD_CTRL">MAC_SWAP_CMD_CTRL (Cmd ↔ Ctrl)</option>
        </select>
        <button class="btn btn-primary" @click="createRoute">建立直连</button>
      </div>
      <div v-if="opMsg" style="margin-top: 8px; font-size: 12px; color: var(--ok)">{{ opMsg }}</div>
    </div>

    <div class="card" style="margin-bottom: 18px">
      <strong style="display: block; margin-bottom: 10px">当前路由矩阵</strong>
      <table>
        <thead>
          <tr>
            <th>ID / Epoch</th>
            <th>源端点</th>
            <th>目的端点</th>
            <th>修饰键策略</th>
            <th>状态 / 直连延迟</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-if="store.routes.length === 0">
            <td colspan="6" style="text-align: center; color: var(--text-muted)">暂无路由</td>
          </tr>
          <tr v-for="r in store.routes" :key="r.route_id">
            <td class="mono">#{{ r.route_id }} / e{{ r.epoch }}</td>
            <td class="mono">{{ r.source_ref }}</td>
            <td class="mono">{{ r.sink_ref }}</td>
            <td><span class="badge badge-off">{{ r.modifier_profile }}</span></td>
            <td>
              <span class="badge" :class="r.status === 'ACTIVE' ? 'badge-ok' : 'badge-warn'">{{ r.status }}</span>
              <span v-if="r.peer_rtt_us" class="mono" style="margin-left: 6px; color: var(--text-muted)">
                {{ (r.peer_rtt_us / 1000).toFixed(2) }} ms
              </span>
            </td>
            <td class="row-actions">
              <button class="btn" @click="releaseSource(r.source_ref)">归还本机</button>
              <button class="btn btn-danger" @click="deleteRoute(r.route_id)">删除</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <div class="card">
      <strong style="display: block; margin-bottom: 10px">全局切机热键槽位</strong>
      <div class="form-row" style="margin-bottom: 12px">
        <input v-model="newSlot.slot" class="input" style="width: 70px" placeholder="槽位" />
        <input v-model="newSlot.hotkey" class="input" style="width: 140px" placeholder="Ctrl+Alt+1" />
        <select v-model="newSlot.target_endpoint_id" class="select" style="min-width: 240px">
          <option value="">选择目标端</option>
          <option v-for="ep in store.sinkEndpoints" :key="ep.endpoint_id" :value="ep.endpoint_id">
            {{ ep.nodeName }} · {{ ep.name }}
          </option>
        </select>
        <button class="btn btn-primary" @click="addHotkeySlot">添加槽位</button>
      </div>
      <table>
        <thead>
          <tr>
            <th>槽位</th>
            <th>快捷键</th>
            <th>目标端点</th>
            <th>修饰键</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="(s, idx) in store.hotkeys" :key="s.slot + '-' + idx">
            <td>{{ s.slot }}</td>
            <td class="mono">{{ s.hotkey }}</td>
            <td class="mono">{{ s.target_endpoint_id }}</td>
            <td>{{ s.modifier_profile }}</td>
            <td><button class="btn btn-danger" @click="removeHotkeySlot(idx)">移除</button></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
