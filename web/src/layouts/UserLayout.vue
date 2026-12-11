<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { ArrowDown, Lock, SwitchButton, Wallet } from '@element-plus/icons-vue'
import ThemePicker from '@/components/ThemePicker.vue'
import IdleOverlay from '@/components/IdleOverlay.vue'
import { useAuthStore } from '@/stores/auth'
import { userNavigation } from '@/router/user-navigation'
import { errorMessage, formatMoney } from '@/utils/format'
import '@/styles/user.css'

const auth = useAuthStore(), route = useRoute(), router = useRouter()
const leaving = ref(false)
const isAdmin = computed(() => auth.user?.role === 'admin')
const home = computed(() => isAdmin.value ? '/admin/overview' : '/console')
const items = computed(() => isAdmin.value ? userNavigation.filter(item => !item.requiresUser) : userNavigation)
const initial = computed(() => auth.user?.username.slice(0, 1).toUpperCase())

async function command(value: string) {
  if (value === 'profile') { await router.push(isAdmin.value ? '/admin/account' : '/profile'); return }
  if (value === 'home') { await router.push(home.value); return }
  if (leaving.value) return
  leaving.value = true
  try { await auth.logout() }
  catch (error) { ElMessage.warning(errorMessage(error)) }
  finally {
    leaving.value = false
    if (!auth.user) await router.replace('/login')
  }
}
</script>

<template>
  <div class="user-shell">
    <header class="user-header">
      <div class="user-header-inner">
        <RouterLink :to="home" class="user-brand" aria-label="AI API Hub 首页">
          <span class="brand-symbol">A<span>H</span></span>
          <span class="user-brand-copy">AI API HUB<small>开发者工作台</small></span>
        </RouterLink>
        <nav class="user-navigation" aria-label="用户导航">
          <RouterLink v-for="item in items" :key="item.path" :to="item.path" :aria-current="route.path === item.path ? 'page' : undefined" :class="{ active: route.path === item.path }">{{ item.title }}</RouterLink>
        </nav>
        <div class="user-header-actions">
          <RouterLink v-if="auth.user && !isAdmin" to="/orders" class="user-balance" aria-label="查看余额与充值订单">
            <el-icon><Wallet /></el-icon><span>余额 <strong class="money">¥{{ formatMoney(auth.user.balance) }}</strong></span>
          </RouterLink>
          <ThemePicker />
          <el-dropdown v-if="auth.user" trigger="click" @command="command">
            <button class="account-button user-account" type="button" :disabled="leaving" aria-label="打开账户菜单">
              <span class="avatar small">{{ initial }}</span><span class="account-name">{{ auth.user.username }}</span><el-icon><ArrowDown /></el-icon>
            </button>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item command="home">{{ isAdmin ? '管理后台' : '用户控制台' }}</el-dropdown-item>
                <el-dropdown-item command="profile" :icon="Lock">{{ isAdmin ? '账户安全' : '个人中心' }}</el-dropdown-item>
                <el-dropdown-item command="logout" divided :icon="SwitchButton" :disabled="leaving">退出登录</el-dropdown-item>
              </el-dropdown-menu>
            </template>
          </el-dropdown>
          <RouterLink v-else to="/login" class="user-signin">登录 / 注册</RouterLink>
        </div>
      </div>
    </header>
    <main id="user-content" class="user-content"><RouterView /></main>
    <footer class="user-footer"><span>AI API HUB · 统一接入，按量计费</span><span>金额单位：元 · 模型单价：元 / 百万 tokens</span></footer>
    <IdleOverlay />
  </div>
</template>
