<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import type { FormInstance, FormRules } from 'element-plus'
import { ArrowRight, Key, Ticket, User } from '@element-plus/icons-vue'
import AuthLayout from '@/layouts/AuthLayout.vue'
import { useAuthStore } from '@/stores/auth'
import { userRedirect } from '@/router/navigation'
import { errorMessage } from '@/utils/format'

const auth = useAuthStore()
const route = useRoute()
const router = useRouter()
const form = ref<FormInstance>()
const busy = ref(false)
const error = ref('')
const credentials = reactive({ username: '', password: '', confirmPassword: '', inviteCode: '', agreed: false })
const rules: FormRules = {
  username: [{ required: true, message: '请输入账号', trigger: 'blur' }],
  password: [{ required: true, message: '请输入密码', trigger: 'blur' }],
  confirmPassword: [
    { required: true, message: '请再次输入密码', trigger: 'blur' },
    { validator: (_rule, value, callback) => value === credentials.password ? callback() : callback(new Error('两次输入的密码不一致')), trigger: 'blur' },
  ],
  agreed: [{ validator: (_rule, value, callback) => value ? callback() : callback(new Error('请先勾选同意项')), trigger: 'change' }],
}

async function submit() {
  if (busy.value || !await form.value?.validate().catch(() => false)) return
  error.value = ''
  busy.value = true
  try {
    const result = await auth.register({
      username: credentials.username.trim(),
      password: credentials.password,
      invite_code: credentials.inviteCode.trim(),
      agreed: credentials.agreed,
    })
    if (result.token) {
      ElMessage.success('注册成功，已为你登录')
      await router.replace(userRedirect(route.query.redirect))
    } else {
      ElMessage.success(result.user.status === 'pending' ? '注册已提交，账号待审核通过后即可登录' : '注册成功，请使用新账号登录')
      await router.replace('/login')
    }
  } catch (cause) {
    error.value = errorMessage(cause)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <AuthLayout eyebrow="CREATE ACCOUNT" title="创建账号" subtitle="填写信息以开通你的 AI API Hub 账户">
    <div class="auth-form-panel">
      <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon role="alert" />
      <el-form ref="form" :model="credentials" :rules="rules" label-position="top" size="large" @submit.prevent="submit">
        <el-form-item label="账号" prop="username">
          <el-input v-model="credentials.username" :prefix-icon="User" placeholder="请输入账号" autocomplete="username" :disabled="busy" />
        </el-form-item>
        <el-form-item label="密码" prop="password">
          <el-input v-model="credentials.password" :prefix-icon="Key" type="password" show-password placeholder="请输入密码" autocomplete="new-password" :disabled="busy" />
        </el-form-item>
        <el-form-item label="确认密码" prop="confirmPassword">
          <el-input v-model="credentials.confirmPassword" :prefix-icon="Key" type="password" show-password placeholder="请再次输入密码" autocomplete="new-password" :disabled="busy" />
        </el-form-item>
        <el-form-item label="邀请码（选填）" prop="inviteCode">
          <el-input v-model="credentials.inviteCode" :prefix-icon="Ticket" placeholder="如有邀请码，请填写" autocomplete="off" :disabled="busy" />
        </el-form-item>
        <el-form-item prop="agreed" class="agreement-item">
          <el-checkbox v-model="credentials.agreed" :disabled="busy">我同意平台服务条款</el-checkbox>
        </el-form-item>
        <el-button type="primary" size="large" native-type="submit" :loading="busy" class="auth-submit">
          注册<el-icon class="el-icon--right"><ArrowRight /></el-icon>
        </el-button>
      </el-form>
      <p class="auth-switch">已有账号？<RouterLink to="/login">返回登录</RouterLink></p>
    </div>
  </AuthLayout>
</template>

<style scoped>
.auth-form-panel { display: grid; gap: 16px; }
.auth-form-panel :deep(.el-alert) { margin-bottom: 4px; }
.auth-form-panel :deep(.el-form-item) { margin-bottom: 18px; }
.auth-form-panel :deep(.agreement-item .el-form-item__content) { line-height: 1.4; }
.auth-submit { width: 100%; margin-top: 4px; }
.auth-switch { margin: 8px 0 0; color: var(--muted); text-align: center; font-size: 13px; }
.auth-switch a { margin-left: 5px; font-weight: 600; }
</style>
