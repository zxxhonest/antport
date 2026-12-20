<script setup lang="ts">
withDefaults(
  defineProps<{
    size?: number
  }>(),
  { size: 24 }
)
</script>

<template>
  <svg
    xmlns="http://www.w3.org/2000/svg"
    viewBox="0 0 64 64"
    fill="none"
    :width="size"
    :height="size"
    aria-label="AntPort"
    class="ant-logo"
  >
    <defs>
      <linearGradient id="antport-logo-bg" x1="0" y1="0" x2="64" y2="64" gradientUnits="userSpaceOnUse">
        <stop offset="0%" stop-color="#4f8cff" />
        <stop offset="100%" stop-color="#2563eb" />
      </linearGradient>
    </defs>
    <rect width="64" height="64" rx="16" fill="url(#antport-logo-bg)" />
    <path d="M27.5 18.5C24.5 13 21 11.5 18 11.5M36.5 18.5C39.5 13 43 11.5 46 11.5" stroke="#fff" stroke-width="3" stroke-linecap="round" />
    <path d="M26 28.5L17 24L13 19M38 28.5L47 24L51 19" stroke="#fff" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" />
    <path d="M25.5 33L16 33L11.5 36.5M38.5 33L48 33L52.5 36.5" stroke="#fff" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" />
    <path d="M26 38L18 44L14.5 51.5M38 38L46 44L49.5 51.5" stroke="#fff" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" />
    <ellipse cx="32" cy="21" rx="6" ry="5.5" fill="#fff" />
    <ellipse cx="32" cy="32.5" rx="5.2" ry="6.2" fill="#fff" />
    <ellipse cx="32" cy="46.5" rx="7.6" ry="9" fill="#fff" />
  </svg>
</template>

<style scoped>
.ant-logo {
  display: block;
  flex-shrink: 0;
  border-radius: 6px;
  box-shadow: 0 0 10px rgba(79, 140, 255, 0.35);
}
</style>
