<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import type { FormInstance, FormRules } from 'element-plus'
import { ArrowRight, Lock, User } from '@element-plus/icons-vue'
import AuthLayout from '@/layouts/AuthLayout.vue'
import { useAuthStore } from '@/stores/auth'
import { adminRedirect, userRedirect } from '@/router/navigation'
import { errorMessage } from '@/utils/format'

const auth = useAuthStore()
const route = useRoute()
const router = useRouter()
const form = ref<FormInstance>()
const busy = ref(false)
const error = ref('')
const credentials = reactive({ username: '', password: '' })
const rules: FormRules = {
  username: [{ required: true, message: '请输入账号', trigger: 'blur' }],
  password: [{ required: true, message: '请输入密码', trigger: 'blur' }],
}

async function submit() {
  if (busy.value || !await form.value?.validate().catch(() => false)) return
  error.value = ''
  busy.value = true
  try {
    const profile = await auth.login(credentials.username.trim(), credentials.password)
    const redirect = profile.role === 'admin' ? adminRedirect(route.query.redirect) : userRedirect(route.query.redirect)
    await router.replace(redirect)
  } catch (cause) {
    error.value = errorMessage(cause)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <AuthLayout eyebrow="AI API HUB" title="欢迎回来" subtitle="登录以继续使用 AI API Hub">
    <div class="auth-form-panel">
      <el-alert v-if="route.query.expired" title="登录状态已失效，请重新登录" type="warning" :closable="false" show-icon />
      <el-alert v-else-if="route.query.unavailable" title="暂时无法验证登录状态，请检查服务连接后重试" type="warning" :closable="false" show-icon />
      <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon role="alert" />
      <el-form ref="form" :model="credentials" :rules="rules" label-position="top" size="large" @submit.prevent="submit">
        <el-form-item label="账号" prop="username">
          <el-input v-model="credentials.username" :prefix-icon="User" placeholder="请输入账号" autocomplete="username" :disabled="busy" />
        </el-form-item>
        <el-form-item label="密码" prop="password">
          <el-input v-model="credentials.password" :prefix-icon="Lock" type="password" show-password placeholder="请输入密码" autocomplete="current-password" :disabled="busy" />
        </el-form-item>
        <el-button type="primary" size="large" native-type="submit" :loading="busy" class="auth-submit">
          登录<el-icon class="el-icon--right"><ArrowRight /></el-icon>
        </el-button>
      </el-form>
      <p class="auth-switch">还没有账号？<RouterLink to="/register">注册账号</RouterLink></p>
    </div>
  </AuthLayout>
</template>

<style scoped>
.auth-form-panel { display: grid; gap: 16px; }
.auth-form-panel :deep(.el-alert) { margin-bottom: 4px; }
.auth-form-panel :deep(.el-form-item) { margin-bottom: 22px; }
.auth-submit { width: 100%; margin-top: 8px; }
.auth-switch { margin: 8px 0 0; color: var(--muted); text-align: center; font-size: 13px; }
.auth-switch a { margin-left: 5px; font-weight: 600; }
</style>
