<script setup lang="ts">
import { computed } from 'vue'
import { useAuthStore } from '@/stores/auth'
import { homePathForRole } from '@/router/navigation'

const auth = useAuthStore()
const destination = computed(() => homePathForRole(auth.user?.role))
const label = computed(() => auth.user?.role === 'admin' ? '返回管理后台' : auth.user?.role === 'user' ? '返回用户控制台' : '返回登录')
</script>

<template>
  <div class="not-found">
    <div class="eyebrow">PAGE NOT FOUND</div>
    <h1>404</h1>
    <p>这个页面不存在，或地址已经变更。</p>
    <RouterLink :to="destination"><el-button type="primary">{{ label }}</el-button></RouterLink>
  </div>
</template>

<style scoped>
.not-found { min-height: 100vh; display: flex; flex-direction: column; justify-content: center; align-items: center; gap: 20px; color: var(--text-primary); }
.not-found h1 { font-size: 72px; }
.not-found p { color: var(--muted); }
</style>
