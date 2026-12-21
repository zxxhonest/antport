<script setup lang="ts">
import { ref } from 'vue'
import { antportApi } from '@/api/client'
import type { EnrollmentTokenDTO } from '@/api/types'

const ttl = ref(600)
const token = ref<EnrollmentTokenDTO | null>(null)
const copied = ref(false)
const copyErr = ref('')

async function generateToken(): Promise<void> {
  copied.value = false
  copyErr.value = ''
  token.value = await antportApi.createEnrollmentToken(ttl.value)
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
    <p class="page-sub">AntPort 内置轻量 ECDSA Root CA，新终端使用一次性口令即可完成免配证书入网。</p>

    <div class="card" style="max-width: 720px">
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
  </section>
</template>
