<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { Refresh } from '@element-plus/icons-vue'
import { userApi } from '@/api/user'
import { getSessionToken } from '@/api/http'
import type { Profile } from '@/api/types'
import { useAuthStore } from '@/stores/auth'
import { errorMessage, formatDate, formatMoney, formatNumber } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'
import ThemePicker from '@/components/ThemePicker.vue'

const auth = useAuthStore(), router = useRouter()
const profile = ref<Profile | null>(null), keyTotal = ref<number | null>(null)
const loading = ref(false), profileError = ref(''), keysLoading = ref(false), keysError = ref('')
const busy = ref(false), passwordError = ref('')
const values = reactive({ old_password: '', new_password: '', confirmation: '' })
let active = true, profileGeneration = 0, keysGeneration = 0

async function loadProfile() {
  const current = ++profileGeneration
  loading.value = true
  profileError.value = ''
  try {
    const result = await userApi.profile()
    if (active && current === profileGeneration) profile.value = result
  } catch (cause) {
    if (active && current === profileGeneration) profileError.value = errorMessage(cause)
  } finally {
    if (active && current === profileGeneration) loading.value = false
  }
}

async function loadKeyCount() {
  const current = ++keysGeneration
  keysLoading.value = true
  keysError.value = ''
  try {
    const result = await userApi.keys({ page: 1, page_size: 1 })
    if (active && current === keysGeneration) keyTotal.value = result.total
  } catch (cause) {
    if (active && current === keysGeneration) keysError.value = errorMessage(cause)
  } finally {
    if (active && current === keysGeneration) keysLoading.value = false
  }
}

async function load() { await Promise.all([loadProfile(), loadKeyCount()]) }
function clearPasswords() { values.old_password = ''; values.new_password = ''; values.confirmation = '' }

async function changePassword() {
  if (busy.value) return
  passwordError.value = ''
  if (!values.old_password) { passwordError.value = '请输入当前密码'; return }
  if (values.new_password.length < 8) { passwordError.value = '新密码至少 8 个字符'; return }
  if (values.new_password !== values.confirmation) { passwordError.value = '两次输入的新密码不一致'; return }
  const submittedToken = getSessionToken()
  busy.value = true
  try {
    // Password whitespace is significant; never trim or include the confirmation in the request.
    await userApi.changePassword({ old_password: values.old_password, new_password: values.new_password })
  } catch (cause) {
    if (active && getSessionToken() === submittedToken) passwordError.value = errorMessage(cause)
    // A 401 from this endpoint means the old password is wrong, not that this session expired.
    if (active) busy.value = false
    return
  }
  clearPasswords()
  // The same invalidated session must be cleared even after this page is destroyed.
  // A later login, including one for the same user, owns a different token.
  if (!submittedToken || getSessionToken() !== submittedToken) {
    if (active) busy.value = false
    return
  }
  auth.clear()
  if (!active) return
  ElMessage.success('密码已修改，所有登录会话已失效，请使用新密码重新登录')
  await router.replace('/login')
}

onMounted(load)
onBeforeUnmount(() => { active = false; profileGeneration++; keysGeneration++; clearPasswords() })
</script>

<template>
  <div class="page-stack user-profile-page">
    <PageHeader title="个人中心" description="账号信息、余额与账户安全">
      <el-button :icon="Refresh" :loading="loading || keysLoading" :disabled="busy" @click="load">刷新资料</el-button>
    </PageHeader>
    <div class="profile-grid">
      <section class="panel" aria-labelledby="profile-info-title" :aria-busy="loading">
        <div class="panel-heading"><h2 id="profile-info-title">账号信息</h2><StatusTag v-if="profile" :value="profile.status" /></div>
        <ErrorState v-if="profileError" :message="profileError" @retry="loadProfile" />
        <el-skeleton v-if="loading && !profile" :rows="8" animated />
        <template v-else-if="profile">
          <div class="profile-identity"><span class="profile-avatar" aria-hidden="true">{{ profile.username.slice(0, 1).toUpperCase() }}</span><div><strong>{{ profile.username }}</strong><p class="muted">账号 #{{ profile.id }} · <StatusTag :value="profile.role" /></p></div></div>
          <dl class="profile-details">
            <div><dt>账户余额</dt><dd class="money">¥ {{ formatMoney(profile.balance) }}</dd></div>
            <div><dt>邮箱</dt><dd>{{ profile.email || '未填写' }}</dd></div>
            <div><dt>注册时间</dt><dd>{{ formatDate(profile.created_at) }}</dd></div>
            <div><dt>最近登录</dt><dd>{{ formatDate(profile.last_login_at) }}</dd></div>
            <div><dt>密钥总数</dt><dd data-testid="key-total">{{ keysLoading ? '加载中…' : keyTotal == null ? '—' : formatNumber(keyTotal) }}<span v-if="keyTotal != null" class="muted">（含停用及吊销）</span></dd></div>
            <div><dt>冻结金额</dt><dd class="money">{{ profile.frozen == null ? '暂无数据' : `¥ ${formatMoney(profile.frozen)}` }}</dd></div>
            <div><dt>可用 Token</dt><dd>{{ profile.available_tokens == null ? '暂无数据' : formatNumber(profile.available_tokens) }}</dd></div>
            <div><dt>余额提醒</dt><dd>{{ profile.low_balance == null ? '暂无数据' : profile.low_balance ? '余额偏低，请及时充值' : '余额正常' }}</dd></div>
            <div><dt>欠费状态</dt><dd>{{ profile.arrears == null ? '暂无数据' : profile.arrears ? '存在欠费，请联系运营核对' : '无欠费' }}</dd></div>
          </dl>
        </template>
        <el-empty v-else-if="!loading && !profileError" description="暂无账户资料" :image-size="70" />
        <ErrorState v-if="keysError" :message="`密钥总数加载失败：${keysError}`" @retry="loadKeyCount" />
        <p class="muted profile-count-note">密钥总数来自服务端分页总数，包含历史吊销记录。</p>
      </section>
      <section class="panel" aria-labelledby="password-title">
        <h2 id="password-title">修改密码</h2>
        <p class="muted password-hint">修改成功后，当前账号的所有登录会话都会失效，需要重新登录。</p>
        <form class="password-form" novalidate @submit.prevent="changePassword">
          <div v-if="passwordError" class="password-error" role="alert">{{ passwordError }}</div>
          <div class="password-field"><label for="profile-old-password">当前密码</label><el-input id="profile-old-password" v-model="values.old_password" type="password" show-password autocomplete="current-password" :disabled="busy" required /></div>
          <div class="password-field"><label for="profile-new-password">新密码</label><el-input id="profile-new-password" v-model="values.new_password" type="password" show-password autocomplete="new-password" :disabled="busy" required aria-describedby="new-password-hint" /><small id="new-password-hint" class="muted">至少 8 个字符</small></div>
          <div class="password-field"><label for="profile-confirmation">确认新密码</label><el-input id="profile-confirmation" v-model="values.confirmation" type="password" show-password autocomplete="new-password" :disabled="busy" required /></div>
          <div><el-button type="primary" native-type="submit" :loading="busy" :disabled="busy">保存修改</el-button></div>
        </form>
      </section>
    </div>
    <section class="panel profile-preferences" aria-labelledby="profile-preferences-title"><div><h2 id="profile-preferences-title">界面偏好</h2><p class="muted">主题颜色保存在当前浏览器，可随时恢复默认设置。</p></div><ThemePicker /></section>
  </div>
</template>

<style scoped>
.profile-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); align-items: start; gap: 24px; }
.profile-identity { display: flex; align-items: center; gap: 16px; margin-block: 24px; }
.profile-identity strong { font-size: 18px; }
.profile-identity p { margin-block: 8px 0; }
.profile-avatar { display: inline-flex; width: 52px; height: 52px; align-items: center; justify-content: center; flex-shrink: 0; border-radius: 14px; background: var(--accent-surface); color: var(--accent-soft); font-size: 22px; font-weight: 650; }
.profile-details { margin: 0; }
.profile-details > div { display: flex; align-items: baseline; justify-content: space-between; gap: 20px; padding-block: 15px; border-bottom: 1px solid var(--line); font-size: 13px; }
.profile-details dt { color: var(--muted); flex-shrink: 0; }
.profile-details dd { margin: 0; text-align: right; overflow-wrap: anywhere; }
.profile-count-note { margin-block: 16px 0; line-height: 1.8; }
.password-hint { line-height: 1.8; margin-block: 14px 26px; }
.password-form { display: grid; gap: 22px; }
.password-field { display: grid; gap: 9px; }
.password-field label { font-size: 13px; color: var(--text-regular); }
.password-error { padding: 12px 14px; color: var(--danger); background: var(--danger-surface); border: 1px solid var(--danger-border); border-radius: 6px; font-size: 13px; line-height: 1.7; }
.profile-preferences { display: flex; justify-content: space-between; align-items: center; gap: 24px; }
.profile-preferences p { margin-block: 10px 0; line-height: 1.8; }
@media (max-width: 850px) { .profile-grid { grid-template-columns: 1fr; } }
</style>
