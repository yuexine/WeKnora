<template>
  <span class="wk-mark" :class="{ named: customName, 'wk-login-mark': login, light }" :title="brand.system_name">
    <img v-if="brand.logo || !customName" :src="brand.logo || defaultLogo" :alt="customName ? '' : brand.system_name"
      :class="[login ? 'logo-image' : 'logo', { normal: brand.logo_dark, own: brand.logo }]" />
    <img v-if="brand.logo_dark && !light" :src="brand.logo_dark" :alt="customName ? '' : brand.system_name"
      :class="[login ? 'logo-image' : 'logo', 'night', 'own']" />
    <span v-if="customName">{{ brand.system_name }}</span>
  </span>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { branding, defaultLogo } from '@/branding'
defineProps<{ login?: boolean; light?: boolean }>()
const brand = branding
const customName = computed(() => brand.value.system_name !== 'WeKnora')
</script>
<style scoped>
.wk-mark { display:inline-flex; align-items:center; gap:6px; min-width:0; max-width:100%; vertical-align:middle; color:var(--td-text-color-primary); }
.wk-mark img { display:block; width:108px; max-width:100%; max-height:34px; object-fit:contain; object-position:left center; }
.wk-login-mark { max-width: min(360px,45vw); }
.wk-login-mark img { width:120px; max-height:40px; }
.wk-mark.named img { width:auto; max-width:40%; }
.wk-mark span { min-width:0; overflow:hidden; white-space:nowrap; text-overflow:ellipsis; font-size:var(--app-text-xl); font-weight:650; }
.wk-login-mark span { font-size:var(--app-text-3xl); }
.wk-mark .night, html[theme-mode="dark"] .wk-mark:not(.light) .normal { display:none; }
html[theme-mode="dark"] .wk-mark .night { display:block; }
html[theme-mode="dark"] .wk-mark:not(.light) img:not(.own) { filter:invert(1) hue-rotate(180deg); }
.wk-mark img.own { filter:none !important; }
@media (max-width: 640px) { .wk-login-mark { max-width:34vw; } .wk-login-mark img { width:88px } .wk-login-mark span { font-size:var(--app-text-lg); } }
</style>
