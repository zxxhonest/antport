<script setup lang="ts">
import { reactive, ref } from 'vue'
import { antportApi } from '@/api/client'
import type { BTDeviceDTO, ShareMode } from '@/api/types'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

const targetNode = reactive<Record<string, string>>({})
const shareMode = reactive<Record<string, ShareMode>>({})
const statusMsg = ref('')
const errMsg = ref('')

const categoryLabels: Record<BTDeviceDTO['category'], string> = {
  keyboard: '蓝牙键盘',
  mouse: '蓝牙鼠标',
  combo: '蓝牙键鼠',
  hid: '蓝牙 HID',
  audio: '蓝牙音频',
  ble: 'BLE 设备',
  other: '其他蓝牙'
}

function getMode(epId: string): ShareMode {
  return shareMode[epId] ?? 'MIRROR'
}

function setMode(epId: string, mode: ShareMode): void {
  shareMode[epId] = mode
}

function activeUsersOf(epId: string) {
  return store.routes
    .filter((r) => r.source_ref === epId && (r.status === 'ACTIVE' || r.status === 'PENDING'))
    .map((r) => {
      const nid = r.sink_ref.split('/')[0]
      const node = store.nodes.find((n) => n.node_id === nid)
      return {
        route_id: r.route_id,
        name: node?.name ?? nid,
        mode: r.share_mode
      }
    })
}

async function attachBTDevice(dev: BTDeviceDTO): Promise<void> {
  statusMsg.value = ''
  errMsg.value = ''
  if (!dev.endpoint_id) return
  const tid = targetNode[dev.endpoint_id]
  if (!tid) {
    errMsg.value = '请先选择要使用该设备的终端'
    return
  }
  const mode = getMode(dev.endpoint_id)
  try {
    await antportApi.createRoute({
      source_ref: dev.endpoint_id,
      target_node_id: tid,
      share_mode: mode
    })
    await store.refreshAll()
    const tName = store.nodes.find((n) => n.node_id === tid)?.name ?? tid
    statusMsg.value = `已让「${tName}」以${mode === 'MIRROR' ? '复制' : '独占'}模式使用「${dev.name}」`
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
</script>

<template>
  <section>
    <h1 class="page-title">终端与蓝牙外设</h1>
    <p class="page-sub">
      每台 ant-agent 自动扫描本机已连接的蓝牙设备；可以直接在这里让其他终端以「复制」或「独占」方式使用某个设备。
    </p>

    <div v-if="errMsg" class="error-banner">{{ errMsg }}</div>
    <div v-if="statusMsg" class="card" style="margin-bottom: 14px; border-color: rgba(34, 197, 94, 0.45); color: #86efac; font-size: 13px">
      {{ statusMsg }}
    </div>

    <div v-if="store.nodes.length === 0" class="card" style="text-align: center; color: var(--text-muted); padding: 40px">
      暂无已注册终端。
    </div>

    <div class="grid-cards">
      <div v-for="n in store.nodes" :key="n.node_id" class="card">
        <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 10px">
          <div>
            <strong style="font-size: 16px">{{ n.name }}</strong>
            <div class="mono" style="color: var(--text-muted)">{{ n.node_id }}</div>
          </div>
          <span class="badge" :class="n.status === 'ONLINE' ? 'badge-ok' : 'badge-off'">{{ n.status }}</span>
        </div>

        <div style="display: flex; gap: 8px; flex-wrap: wrap; margin-bottom: 12px">
          <span class="badge badge-accent">{{ n.os_type }}</span>
          <span class="badge badge-off">{{ n.location_tag || 'Default' }}</span>
          <span v-if="n.ctrl_rtt_us" class="badge badge-off">
            控制面 {{ (n.ctrl_rtt_us / 1000).toFixed(2) }} ms
          </span>
        </div>

        <div style="margin-bottom: 12px; font-size: 12px; color: var(--text-muted)">
          <div>直连地址：<span class="mono">{{ (n.data_plane_addrs ?? []).join(', ') || '-' }}</span></div>
        </div>

        <div style="border-top: 1px solid var(--border); padding-top: 10px">
          <div style="font-size: 12px; color: var(--text-muted); margin-bottom: 8px">
            已连接蓝牙设备 ({{ (n.bluetooth_devices ?? []).length }})
          </div>
          <div v-if="(n.bluetooth_devices ?? []).length === 0" style="font-size: 12px; color: var(--text-muted); padding: 4px 0">
            未检测到已连接的蓝牙设备
          </div>

          <div
            v-for="dev in n.bluetooth_devices ?? []"
            :key="dev.mac"
            style="background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 10px; margin-bottom: 8px"
          >
            <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px">
              <div>
                <strong style="font-size: 13px">{{ dev.name }}</strong>
                <div class="mono" style="color: var(--text-muted); font-size: 11px">
                  {{ dev.mac }}<span v-if="dev.hid_path"> · {{ dev.hid_path }}</span>
                </div>
              </div>
              <span class="badge badge-ok">{{ categoryLabels[dev.category] ?? dev.category }}</span>
            </div>

            <div v-if="dev.endpoint_id && activeUsersOf(dev.endpoint_id).length > 0" style="display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 8px">
              <span
                v-for="u in activeUsersOf(dev.endpoint_id)"
                :key="u.route_id"
                class="badge"
                :class="u.mode === 'MIRROR' ? 'badge-accent' : 'badge-warn'"
                style="gap: 6px"
              >
                {{ u.name }} 正在{{ u.mode === 'MIRROR' ? '复制' : '独占' }}使用
                <button
                  style="background: none; border: none; color: inherit; cursor: pointer; padding: 0; font-weight: 700"
                  title="释放"
                  @click="detachRoute(u.route_id)"
                >
                  ×
                </button>
              </span>
            </div>

            <div
              v-if="dev.endpoint_id && ['keyboard', 'mouse', 'combo', 'hid'].includes(dev.category)"
              class="form-row"
              style="gap: 6px; font-size: 12px"
            >
              <span style="color: var(--text-muted)">在</span>
              <select v-model="targetNode[dev.endpoint_id]" class="select" style="flex: 1; min-width: 110px; font-size: 12px">
                <option value="">选择终端...</option>
                <option
                  v-for="other in store.onlineNodes.filter((x) => x.node_id !== n.node_id)"
                  :key="other.node_id"
                  :value="other.node_id"
                >
                  {{ other.name }}
                </option>
              </select>
              <select
                :value="getMode(dev.endpoint_id)"
                class="select"
                style="font-size: 12px"
                @change="setMode(dev.endpoint_id, ($event.target as HTMLSelectElement).value as ShareMode)"
              >
                <option value="MIRROR">复制</option>
                <option value="EXCLUSIVE">独占</option>
              </select>
              <button class="btn btn-primary" style="padding: 6px 10px; font-size: 12px" @click="attachBTDevice(dev)">
                使用
              </button>
            </div>
            <div v-else-if="dev.category === 'audio'" style="font-size: 11px; color: var(--text-muted)">
              已发现蓝牙音频设备（Phase 2 接入直连使用）
            </div>
          </div>
        </div>

        <div v-if="n.status === 'OFFLINE'" style="display: flex; justify-content: flex-end; margin-top: 10px">
          <button class="btn btn-danger" @click="removeNode(n.node_id)">移除离线节点</button>
        </div>
      </div>
    </div>
  </section>
</template>
