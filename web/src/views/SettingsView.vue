<script setup lang="ts">
import { ref } from 'vue'
import { antportApi } from '@/api/client'
import type { EnrollmentTokenDTO } from '@/api/types'

const ttl = ref(600)
const token = ref<EnrollmentTokenDTO | null>(null)
const copied = ref(false)

async function generateToken(): Promise<void> {
  copied.value = false
  token.value = await antportApi.createEnrollmentToken(ttl.value)
}

async function copyJoinCmd(): Promise<void> {
  if (!token.value) return
  const cmd = `ant-agent join --hub ${token.value.hub_addr} --token ${token.value.token}`
  await navigator.clipboard.writeText(cmd)
  copied.value = true
}
</script>

<template>
  <section>
    <h1 class="page-title">系统设置与证书管理</h1>
    <p class="page-sub">AntPort 内置轻量 ECDSA Root CA，新终端使用一次性 Token 完成免手工配证书入网。</p>

    <div class="card" style="max-width: 720px">
      <strong style="display: block; margin-bottom: 10px">生成终端入网口令 (Enrollment Token)</strong>
      <div class="form-row">
        <label style="font-size: 13px; color: var(--text-muted)">有效期（秒）</label>
        <input v-model.number="ttl" type="number" class="input" style="width: 110px" />
        <button class="btn btn-primary" @click="generateToken">生成一次性口令</button>
      </div>

      <div
        v-if="token"
        style="margin-top: 16px; padding: 14px; background: var(--bg); border: 1px solid var(--border); border-radius: 8px"
      >
        <div style="margin-bottom: 6px; font-size: 12px; color: var(--text-muted)">
          过期时间：{{ token.expires_at }}
        </div>
        <div class="mono" style="font-size: 16px; font-weight: 700; color: var(--accent); margin-bottom: 10px">
          {{ token.token }}
        </div>
        <div class="mono" style="color: var(--text); margin-bottom: 10px; word-break: break-all">
          ant-agent join --hub {{ token.hub_addr }} --token {{ token.token }}
        </div>
        <button class="btn" @click="copyJoinCmd">{{ copied ? '已复制命令' : '复制入网命令' }}</button>
      </div>
    </div>
  </section>
</template>
