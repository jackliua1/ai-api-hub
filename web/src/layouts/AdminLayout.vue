<script setup lang="ts">
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { DataBoard, OfficeBuilding, Connection, Box, PriceTag, User, Ticket, Wallet, Coin, Search, TrendCharts, Document, Bell, Setting, Lock, Fold, Expand, ArrowDown, SwitchButton, Warning } from '@element-plus/icons-vue'
import type { Component } from 'vue'
import { adminNavigation as navigation } from '@/router/adminNavigation'
import { useAuthStore } from '@/stores/auth'
import { errorMessage } from '@/utils/format'
import ThemePicker from '@/components/ThemePicker.vue'
import IdleOverlay from '@/components/IdleOverlay.vue'

const route = useRoute(), router = useRouter(), auth = useAuthStore()
const collapsed = ref(false), leaving = ref(false)
const icons: Record<string, Component> = { DataBoard, OfficeBuilding, Connection, Box, PriceTag, User, Ticket, Wallet, Coin, Search, TrendCharts, Document, Bell, Setting, Lock, Warning }
async function command(value: string) {
  if (value === 'account') { await router.push('/admin/account'); return }
  if (leaving.value) return
  leaving.value = true
  try { await auth.logout() } catch (error) { ElMessage.warning(errorMessage(error)) }
  finally { leaving.value = false; await router.replace('/login') }
}
</script>
<template>
  <div class="admin-shell" :class="{ collapsed }">
    <aside class="sidebar" aria-label="管理导航">
      <RouterLink to="/admin/overview" class="brand"><span class="brand-symbol">A<span>H</span></span><span class="brand-copy">AI API HUB<small>管理控制台</small></span></RouterLink>
      <nav class="side-nav">
        <section v-for="group in navigation" :key="group.label" class="nav-group">
          <div class="nav-group-title">{{ group.label }}</div>
          <RouterLink v-for="item in group.items" :key="item.path" :to="item.path" :title="item.title" class="nav-item" :class="{ active: route.path === item.path }">
            <el-icon><component :is="icons[item.icon]" /></el-icon><span class="nav-label">{{ item.title }}</span><span v-if="route.path === item.path" class="active-dot" />
          </RouterLink>
        </section>
      </nav>
      <div class="sidebar-footer"><span class="avatar">{{ auth.user?.username.slice(0, 1).toUpperCase() }}</span><div class="nav-label"><strong>{{ auth.user?.username }}</strong><small>管理员工作区</small></div></div>
    </aside>
    <header class="topbar">
      <div class="topbar-start"><el-button text circle :aria-label="collapsed ? '展开导航' : '收起导航'" @click="collapsed = !collapsed"><el-icon :size="19"><Expand v-if="collapsed" /><Fold v-else /></el-icon></el-button><span class="breadcrumb-root">管理后台</span><span class="breadcrumb-separator">/</span><span>{{ route.meta.title }}</span></div>
      <div class="topbar-end"><span class="workspace-badge">ADMIN WORKSPACE</span><ThemePicker /><el-dropdown trigger="click" @command="command"><button class="account-button" :disabled="leaving"><span class="avatar small">{{ auth.user?.username.slice(0, 1).toUpperCase() }}</span><span class="account-name">{{ auth.user?.username }}</span><el-icon><ArrowDown /></el-icon></button><template #dropdown><el-dropdown-menu><el-dropdown-item command="account" :icon="Lock">账户安全</el-dropdown-item><el-dropdown-item command="logout" divided :icon="SwitchButton">退出登录</el-dropdown-item></el-dropdown-menu></template></el-dropdown></div>
    </header>
    <main class="main-content"><RouterView /></main>
    <IdleOverlay />
  </div>
</template>
