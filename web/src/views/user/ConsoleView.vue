<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { ArrowRight, Refresh } from '@element-plus/icons-vue'
import type { PublicAnnouncement, PublicStatus, UserRequestRow, UserUsageRow } from '@/api/types'
import { publicApi } from '@/api/public'
import { userApi } from '@/api/user'
import ErrorState from '@/components/ErrorState.vue'
import PageHeader from '@/components/PageHeader.vue'
import StatusTag from '@/components/StatusTag.vue'
import UserUsageChart from '@/components/user/UserUsageChart.vue'
import { useAuthStore } from '@/stores/auth'
import { errorMessage, formatDate, formatMoney, formatNumber, utcToday } from '@/utils/format'
import { padUtcDailyUsage, successRate, sumUsage, type UsageRange } from '@/utils/user-metrics'

const auth = useAuthStore()
const profileLoading = ref(false), profileError = ref('')
const usageLoading = ref(false), usageError = ref(''), usageRows = ref<UserUsageRow[] | null>(null)
const requestsLoading = ref(false), requestsError = ref(''), requests = ref<UserRequestRow[]>([])
const statusLoading = ref(false), statusError = ref(''), status = ref<PublicStatus>()
const announcementsLoading = ref(false), announcementsError = ref(''), announcements = ref<PublicAnnouncement[]>([])
let active = true
let profileGeneration = 0, usageGeneration = 0, requestsGeneration = 0, statusGeneration = 0, announcementsGeneration = 0

const dailyRows = computed(() => usageRows.value == null ? [] : padUtcDailyUsage(usageRows.value, '7d'))
const todayUsage = computed(() => dailyRows.value.find(row => row.date === utcToday()))
const averageDailySpend = computed(() => {
  const total = sumUsage(dailyRows.value, 'cost')
  return total == null ? null : total / 7
})
const estimatedDays = computed(() => {
  const balance = auth.user?.balance
  const average = averageDailySpend.value
  if (balance == null || average == null || average <= 0 || balance < 0) return null
  return balance / average
})
const estimatedDaysLabel = computed(() => {
  if (auth.user?.arrears === true || (auth.user?.balance != null && auth.user.balance < 0)) return '已欠费'
  const days = estimatedDays.value
  if (days == null) return '—'
  return days < 1 ? '不足 1 天' : `约 ${Math.floor(days)} 天`
})
const todaySuccessRate = computed(() => successRate(todayUsage.value?.calls, todayUsage.value?.failed_calls))
const displayName = computed(() => auth.user?.username || '用户')

async function loadProfile() {
  const current = ++profileGeneration
  profileLoading.value = true; profileError.value = ''
  try {
    await auth.refreshProfile()
  } catch (cause) {
    if (active && current === profileGeneration) profileError.value = errorMessage(cause)
  } finally {
    if (active && current === profileGeneration) profileLoading.value = false
  }
}
async function loadUsage() {
  const current = ++usageGeneration
  usageLoading.value = true; usageError.value = ''
  try {
    const result = await userApi.usage({ range: '7d', group: 'day' })
    if (!active || current !== usageGeneration) return
    usageRows.value = result.items
  } catch (cause) {
    if (active && current === usageGeneration) usageError.value = errorMessage(cause)
  } finally {
    if (active && current === usageGeneration) usageLoading.value = false
  }
}
async function loadRequests() {
  const current = ++requestsGeneration
  requestsLoading.value = true; requestsError.value = ''
  try {
    const result = await userApi.requests({ range: '7d', page: 1, page_size: 5 })
    if (!active || current !== requestsGeneration) return
    requests.value = result.items
  } catch (cause) {
    if (active && current === requestsGeneration) requestsError.value = errorMessage(cause)
  } finally {
    if (active && current === requestsGeneration) requestsLoading.value = false
  }
}
async function loadStatus() {
  const current = ++statusGeneration
  statusLoading.value = true; statusError.value = ''
  try {
    const result = await publicApi.status()
    if (!active || current !== statusGeneration) return
    status.value = result
  } catch (cause) {
    if (active && current === statusGeneration) statusError.value = errorMessage(cause)
  } finally {
    if (active && current === statusGeneration) statusLoading.value = false
  }
}
async function loadAnnouncements() {
  const current = ++announcementsGeneration
  announcementsLoading.value = true; announcementsError.value = ''
  try {
    const result = await publicApi.announcements()
    if (!active || current !== announcementsGeneration) return
    announcements.value = result.items.slice(0, 3)
  } catch (cause) {
    if (active && current === announcementsGeneration) announcementsError.value = errorMessage(cause)
  } finally {
    if (active && current === announcementsGeneration) announcementsLoading.value = false
  }
}
function retryAll() { void Promise.all([loadProfile(), loadUsage(), loadRequests(), loadStatus(), loadAnnouncements()]) }
function requestKeyLabel(row: UserRequestRow) { return row.key_name || row.key_prefix || (row.api_key_id == null ? '—' : `Key #${row.api_key_id}`) }
function formatAvailability(value: number | null | undefined) {
  return value == null || !Number.isFinite(value) ? '—' : `${(value * 100).toFixed(2)}%`
}
function formatPercent(value: number | null) { return value == null ? '—' : `${value.toFixed(2)}%` }

onMounted(() => {
  void loadProfile(); void loadUsage(); void loadRequests(); void loadStatus(); void loadAnnouncements()
})
onBeforeUnmount(() => {
  active = false
  profileGeneration++; usageGeneration++; requestsGeneration++; statusGeneration++; announcementsGeneration++
})
</script>

<template>
  <div class="page-stack user-console-page">
    <PageHeader title="控制台" :description="`你好，${displayName}。这里是你的账户与调用概况。`">
      <el-button :icon="Refresh" @click="retryAll">刷新全部</el-button>
    </PageHeader>

    <ErrorState v-if="profileError" :message="profileError" @retry="loadProfile" />
    <section v-loading="profileLoading || usageLoading" class="metric-grid console-metrics" :aria-busy="profileLoading || usageLoading" aria-label="账户概况">
      <article class="metric-card"><div class="metric-label">账户余额</div><div class="metric-value">{{ formatMoney(auth.user?.balance) }}</div><div class="metric-caption">冻结中 {{ formatMoney(auth.user?.frozen) }}</div></article>
      <article class="metric-card"><div class="metric-label">今日消费</div><div class="metric-value accent-value">{{ formatMoney(todayUsage?.cost) }}</div><div class="metric-caption">近 7 日均耗 {{ averageDailySpend == null ? '—' : `¥ ${formatMoney(averageDailySpend)}` }} / 日</div></article>
      <article class="metric-card"><div class="metric-label">今日调用</div><div class="metric-value">{{ formatNumber(todayUsage?.calls) }}</div><div class="metric-caption">成功率 {{ formatPercent(todaySuccessRate) }}</div></article>
      <article class="metric-card"><div class="metric-label">可用 Tokens</div><div class="metric-value">{{ formatNumber(auth.user?.available_tokens) }}</div><div class="metric-caption">今日已用 {{ formatNumber(todayUsage?.total_tokens) }} · 可用量为后端估算</div></article>
    </section>

    <div v-if="auth.user?.low_balance === true || auth.user?.arrears === true" class="balance-alert" :class="auth.user?.arrears === true ? 'is-danger' : 'is-warning'" role="status">
      <div><strong>{{ auth.user?.arrears === true ? '账户存在欠费' : '余额偏低' }}</strong><span>当前余额 {{ formatMoney(auth.user?.balance) }} · 近 7 日均耗 {{ averageDailySpend == null ? '—' : `¥ ${formatMoney(averageDailySpend)} / 日` }} · 预计可用 {{ estimatedDaysLabel }}</span></div>
      <RouterLink to="/orders"><el-button type="primary" size="small">前往充值<el-icon class="el-icon--right"><ArrowRight /></el-icon></el-button></RouterLink>
    </div>
    <div v-else-if="auth.user?.low_balance == null || auth.user?.arrears == null" class="derived-note" role="status">账户余额预警信息暂不可用；数据由账户服务提供。</div>

    <div class="console-grid">
      <section class="panel" aria-label="近七日消费趋势">
        <div class="panel-heading"><div><h2>近 7 日消费趋势</h2><p class="muted">按 UTC 日期统计 · 元</p></div><RouterLink to="/usage">查看用量 →</RouterLink></div>
        <ErrorState v-if="usageError" :message="usageError" @retry="loadUsage" />
        <div v-else-if="usageLoading && usageRows == null" class="panel-placeholder" role="status">正在加载消费趋势…</div>
        <el-empty v-else-if="usageRows != null && !usageRows.length" description="暂无调用数据" :image-size="72" />
        <div v-else-if="usageRows != null" v-loading="usageLoading"><UserUsageChart :rows="dailyRows" group="day" /></div>
        <div v-else class="panel-placeholder" role="status">消费趋势尚未读取</div>
      </section>
      <section class="panel status-panel" aria-label="平台状态与时段规则" :aria-busy="statusLoading">
        <div class="panel-heading"><div><h2>平台状态</h2><p class="muted">24 小时可用率与当前时段规则</p></div><el-button text :icon="Refresh" :loading="statusLoading" aria-label="刷新平台状态" @click="loadStatus" /></div>
        <ErrorState v-if="statusError" :message="statusError" @retry="loadStatus" />
        <div v-else-if="statusLoading && !status" class="panel-placeholder" role="status">正在读取平台状态…</div>
        <template v-else-if="status">
          <div class="availability"><span>近 24 小时可用率</span><strong>{{ formatAvailability(status.availability_24h) }}</strong></div>
          <div v-if="status.active_rules?.length" class="active-rule-list"><div v-for="(rule, index) in status.active_rules" :key="`${rule.model}-${rule.label}-${index}`"><span><strong>{{ rule.model }}</strong><small>{{ rule.label }}</small></span><StatusTag :value="`×${rule.sale_multiplier}`" /></div></div>
          <p v-else class="muted no-rules">当前无生效时段倍率</p>
        </template>
        <el-empty v-else description="暂无状态数据" :image-size="65" />
      </section>
    </div>

    <section class="panel" aria-label="最近请求" :aria-busy="requestsLoading">
      <div class="panel-heading"><div><h2>最近请求</h2><p class="muted">仅显示平台模型与用户用量，不含上游信息</p></div><RouterLink to="/usage">查看全部<el-icon class="el-icon--right"><ArrowRight /></el-icon></RouterLink></div>
      <ErrorState v-if="requestsError" :message="requestsError" @retry="loadRequests" />
      <el-table v-else :data="requests" v-loading="requestsLoading" row-key="request_id" empty-text="暂无请求记录">
        <el-table-column label="时间" min-width="165"><template #default="{ row }">{{ formatDate(row.created_at) }}</template></el-table-column>
        <el-table-column prop="model" label="模型" min-width="165" />
        <el-table-column label="密钥" min-width="150"><template #default="{ row }">{{ requestKeyLabel(row) }}</template></el-table-column>
        <el-table-column label="Tokens" min-width="130" align="right"><template #default="{ row }">{{ formatNumber(row.total_tokens) }}</template></el-table-column>
        <el-table-column label="消费 / 元" min-width="130" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.cost) }}</span></template></el-table-column>
        <el-table-column label="状态" min-width="140"><template #default="{ row }"><StatusTag :value="row.status" /><el-tag v-if="row.retry_count > 1" type="warning" effect="plain" size="small" class="retry-tag">重试 ×{{ row.retry_count }}</el-tag></template></el-table-column>
      </el-table>
    </section>

    <section class="panel quick-links">
      <div class="panel-heading"><div><h2>快速开始</h2><p class="muted">配置密钥并连接兼容 OpenAI 的接口</p></div><RouterLink to="/docs">接入文档<el-icon class="el-icon--right"><ArrowRight /></el-icon></RouterLink></div>
      <div class="quick-actions"><RouterLink to="/keys"><el-button type="primary">管理 API 密钥</el-button></RouterLink><RouterLink to="/prices"><el-button>查看实时价格</el-button></RouterLink></div>
    </section>

    <section class="panel" aria-label="最新公告" :aria-busy="announcementsLoading">
      <div class="panel-heading"><div><h2>最新公告</h2><p class="muted">平台通知与价格调整</p></div><RouterLink to="/announcements">全部公告<el-icon class="el-icon--right"><ArrowRight /></el-icon></RouterLink></div>
      <ErrorState v-if="announcementsError" :message="announcementsError" @retry="loadAnnouncements" />
      <div v-else-if="announcementsLoading && !announcements.length" class="panel-placeholder" role="status">正在加载公告…</div>
      <el-empty v-else-if="!announcements.length" description="暂无公告" :image-size="70" />
      <ul v-else class="announcement-list"><li v-for="announcement in announcements" :key="announcement.id"><StatusTag :value="announcement.level" /><RouterLink to="/announcements" class="announcement-title">{{ announcement.title }}</RouterLink><time>{{ formatDate(announcement.published_at) }}</time></li></ul>
    </section>
  </div>
</template>

<style scoped>
.user-console-page { gap: 20px; }
.console-metrics { grid-template-columns: repeat(4, minmax(0, 1fr)); }
.metric-value { font-size: clamp(20px, 2vw, 30px); }
.accent-value { color: var(--accent-soft); }
.metric-caption { min-height: 18px; line-height: 1.55; }
.balance-alert { display: flex; align-items: center; justify-content: space-between; gap: 18px; padding: 15px 18px; border: 1px solid var(--warning); border-radius: 9px; background: var(--warning-surface); color: var(--text-primary); }
.balance-alert.is-danger { border-color: var(--danger-border); background: var(--danger-surface); }
.balance-alert > div { display: grid; gap: 4px; font-size: 12px; }.balance-alert strong { font-size: 14px; }.derived-note { border: 1px solid var(--line); border-radius: 8px; padding: 12px 16px; color: var(--muted); font-size: 12px; }
.console-grid { display: grid; grid-template-columns: minmax(0, 1.7fr) minmax(280px, 1fr); gap: 20px; }
.panel-heading p { margin: 5px 0 0; }.panel-heading > a { white-space: nowrap; font-size: 12px; }.panel-placeholder { padding: 45px 16px; color: var(--muted); text-align: center; font-size: 13px; }
.availability { display: flex; align-items: baseline; justify-content: space-between; gap: 12px; padding: 10px 0 18px; border-bottom: 1px solid var(--line); color: var(--muted); font-size: 12px; }.availability strong { color: var(--success); font-size: 23px; font-variant-numeric: tabular-nums; }
.active-rule-list { display: grid; gap: 12px; padding-top: 15px; }.active-rule-list > div { display: flex; justify-content: space-between; gap: 12px; align-items: center; }.active-rule-list span { display: grid; gap: 3px; min-width: 0; }.active-rule-list strong { font: 12px Consolas, monospace; }.active-rule-list small { color: var(--muted); font-size: 11px; }.no-rules { padding: 18px 0; margin: 0; }
.retry-tag { margin-left: 6px; }.quick-actions { display: flex; gap: 10px; }.announcement-list { list-style: none; padding: 0; margin: 0; display: grid; }.announcement-list li { display: flex; align-items: center; gap: 12px; min-width: 0; padding: 11px 0; border-bottom: 1px solid var(--line); }.announcement-list li:last-child { border-bottom: 0; }.announcement-title { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text-primary); flex: 1; }.announcement-title:hover { color: var(--accent-soft); }.announcement-list time { color: var(--muted); font-size: 11px; white-space: nowrap; }
@media (max-width: 1080px) { .console-grid { grid-template-columns: 1fr; } }
@media (max-width: 760px) { .console-metrics { grid-template-columns: repeat(2, minmax(0, 1fr)); }.balance-alert { align-items: flex-start; flex-direction: column; } }
</style>
