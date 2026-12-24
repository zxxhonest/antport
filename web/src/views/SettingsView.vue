<script setup lang="ts">
import { ref, watch } from 'vue'
import { antportApi } from '@/api/client'
import type { EnrollmentTokenDTO, RoamingClusterConfigDTO } from '@/api/types'
import { useTopologyStore } from '@/stores/topology'

const store = useTopologyStore()

const ttl = ref(600)
const token = ref<EnrollmentTokenDTO | null>(null)
const copied = ref(false)
const copyErr = ref('')

const roamDraft = ref<RoamingClusterConfigDTO | null>(null)
const roamMsg = ref('')
const roamErr = ref('')

watch(
  () => store.roamingConfig,
  (cfg) => {
    if (cfg && !roamDraft.value) {
      roamDraft.value = JSON.parse(JSON.stringify(cfg)) as RoamingClusterConfigDTO
    }
  },
  { immediate: true }
)

async function generateToken(): Promise<void> {
  copied.value = false
  copyErr.value = ''
  token.value = await antportApi.createEnrollmentToken(ttl.value)
}

async function saveRoamingPolicy(): Promise<void> {
  if (!roamDraft.value) return
  roamMsg.value = ''
  roamErr.value = ''
  try {
    const saved = await antportApi.saveRoamingConfig(roamDraft.value)
    store.roamingConfig = saved
    roamDraft.value = JSON.parse(JSON.stringify(saved)) as RoamingClusterConfigDTO
    roamMsg.value = '漫游集群策略已保存并持久化。'
  } catch (e) {
    roamErr.value = e instanceof Error ? e.message : String(e)
  }
}

async function generateStaticForPolicy(): Promise<void> {
  if (!roamDraft.value) return
  const res = await antportApi.generateStaticAddr()
  roamDraft.value.ble_policy.cluster_ble_addr = res.addr
  roamDraft.value.ble_policy.addr_type = 'random'
}

async function copyJoinCmd(): Promise<void> {
  if (!token.value) return
  const cmd = `ant-agent join --hub ${token.value.hub_addr} --token ${token.value.token}`
  copyErr.value = ''
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(cmd)
    } else {
      // Fallback for plain HTTP LAN access on mobile browsers.
      const ta = document.createElement('textarea')
      ta.value = cmd
      ta.style.position = 'fixed'
      ta.style.opacity = '0'
      document.body.appendChild(ta)
      ta.focus()
      ta.select()
      document.execCommand('copy')
      document.body.removeChild(ta)
    }
    copied.value = true
  } catch {
    copyErr.value = '复制失败，请长按命令文本手动复制'
  }
}
</script>

<template>
  <section>
    <h1 class="page-title">系统设置</h1>
    <p class="page-sub">AntPort 内置轻量 ECDSA Root CA，同时管理全屋蓝牙漫游集群策略。</p>

    <div class="card" style="max-width: 760px; margin-bottom: 16px">
      <div class="section-title"><span>生成终端入网口令</span></div>

      <div class="field" style="margin-bottom: 12px">
        <label class="field-label">有效期（秒）</label>
        <input v-model.number="ttl" type="number" inputmode="numeric" class="input" />
      </div>

      <button class="btn btn-primary btn-block" @click="generateToken">生成一次性口令</button>

      <div v-if="token" class="sub-card" style="margin-top: 14px">
        <div style="margin-bottom: 6px; font-size: 12px; color: var(--text-muted)">
          过期时间：{{ token.expires_at }}
        </div>
        <div class="mono" style="font-size: 20px; font-weight: 700; color: var(--accent); margin-bottom: 10px; letter-spacing: 0.04em">
          {{ token.token }}
        </div>
        <div class="mono" style="color: var(--text); margin-bottom: 12px; word-break: break-all; line-height: 1.5; background: var(--surface); padding: 10px; border-radius: 8px; border: 1px solid var(--border)">
          ant-agent join --hub {{ token.hub_addr }} --token {{ token.token }}
        </div>
        <button class="btn btn-block" @click="copyJoinCmd">{{ copied ? '已复制命令' : '复制入网命令' }}</button>
        <div v-if="copyErr" style="margin-top: 8px; font-size: 12px; color: #fca5a5">{{ copyErr }}</div>
      </div>
    </div>

    <!-- Cluster Roaming Policy -->
    <div v-if="roamDraft" class="card" style="max-width: 760px">
      <div class="section-title">
        <span>蓝牙漫游集群策略</span>
        <span class="badge badge-accent">{{ roamDraft.ble_policy.resolved_mode }}</span>
      </div>

      <div v-if="roamErr" class="error-banner">{{ roamErr }}</div>
      <div v-if="roamMsg" class="notice-ok">{{ roamMsg }}</div>

      <div class="field-label" style="margin-bottom: 8px; font-weight: 600">轨道 A · BLE 伪装认证策略</div>
      <div class="form-grid" style="margin-bottom: 14px">
        <div class="field">
          <label class="field-label">地址协商模式</label>
          <select v-model="roamDraft.ble_policy.mode" class="select">
            <option value="auto">自动协商 (auto)</option>
            <option value="static_random_optimal">最优全可控 Static Random</option>
            <option value="anchor_public_clone">混合兼容 Anchor Public</option>
          </select>
        </div>
        <div class="field">
          <label class="field-label">集群虚拟 BLE 地址</label>
          <div style="display: flex; gap: 6px">
            <input v-model="roamDraft.ble_policy.cluster_ble_addr" class="input mono" style="flex: 1" />
            <button type="button" class="btn btn-sm" @click="generateStaticForPolicy">随机生成</button>
          </div>
        </div>
        <div class="field">
          <label class="field-label">掉线触发阈值 (dBm)</label>
          <input v-model.number="roamDraft.ble_policy.rssi_drop_threshold_dbm" type="number" class="input" />
        </div>
        <div class="field">
          <label class="field-label">竞价窗口 (ms)</label>
          <input v-model.number="roamDraft.ble_policy.bid_window_ms" type="number" class="input" />
        </div>
        <div class="field">
          <label class="field-label">防回弹拉黑冷却 (s)</label>
          <input v-model.number="roamDraft.ble_policy.block_cooldown_seconds" type="number" class="input" />
        </div>
        <div class="field">
          <label class="field-label">漫游保护冷却 (s)</label>
          <input v-model.number="roamDraft.ble_policy.roam_cooldown_seconds" type="number" class="input" />
        </div>
        <div class="field">
          <label class="field-label">GATT 探测间隔 (ms)</label>
          <input v-model.number="roamDraft.ble_policy.gatt_probe_interval_ms" type="number" min="500" max="60000" class="input" placeholder="2500" />
        </div>
        <div class="field">
          <label class="field-label">按键后活跃探测窗口 (秒，0=始终)</label>
          <input v-model.number="roamDraft.ble_policy.gatt_probe_idle_window_s" type="number" min="0" class="input" placeholder="180" />
        </div>
      </div>
      <div style="display: flex; gap: 16px; flex-wrap: wrap; margin-bottom: 14px; font-size: 13px">
        <label style="display: inline-flex; align-items: center; gap: 6px; cursor: pointer">
          <input v-model="roamDraft.ble_policy.gatt_probe_enabled" type="checkbox" />
          启用 Windows GATT 延迟与丢包探测（默认仅在有输入后 3 分钟内探测，方便设备休眠）
        </label>
      </div>

      <div class="field-label" style="margin-bottom: 8px; font-weight: 600">轨道 B · 经典蓝牙多配对保守策略</div>
      <div class="form-grid" style="margin-bottom: 12px">
        <div class="field">
          <label class="field-label">安全信号底线 (dBm)</label>
          <input v-model.number="roamDraft.classic_bt_policy.rssi_safe_floor_dbm" type="number" class="input" />
        </div>
        <div class="field">
          <label class="field-label">切换滞回差值 (dB)</label>
          <input v-model.number="roamDraft.classic_bt_policy.hysteresis_margin_db" type="number" class="input" />
        </div>
        <div class="field">
          <label class="field-label">持续保持时间 (s)</label>
          <input v-model.number="roamDraft.classic_bt_policy.trigger_hold_seconds" type="number" class="input" />
        </div>
        <div class="field">
          <label class="field-label">防回弹拉黑冷却 (s)</label>
          <input v-model.number="roamDraft.classic_bt_policy.block_cooldown_seconds" type="number" class="input" />
        </div>
      </div>

      <div style="display: flex; gap: 16px; flex-wrap: wrap; margin-bottom: 14px; font-size: 13px">
        <label style="display: inline-flex; align-items: center; gap: 6px; cursor: pointer">
          <input v-model="roamDraft.classic_bt_policy.prefer_multipoint_standby" type="checkbox" />
          优先启用 Multipoint 双连待机（近似零断流）
        </label>
        <label style="display: inline-flex; align-items: center; gap: 6px; cursor: pointer">
          <input v-model="roamDraft.classic_bt_policy.use_ble_rssi_sniffing" type="checkbox" />
          启用双模 BLE IRK 被动测距
        </label>
      </div>

      <button class="btn btn-primary btn-block" @click="saveRoamingPolicy">保存漫游策略</button>
    </div>
  </section>
</template>
