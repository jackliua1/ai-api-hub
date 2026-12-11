<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { Refresh, ArrowRight, TrendCharts, Wallet, DataAnalysis, Connection } from '@element-plus/icons-vue'
import { insightsApi, type Overview, type UsageRow } from '@/api/insights'
import { formatMoney, formatNumber, utcToday, errorMessage } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import RevenueChart from '@/components/RevenueChart.vue'
const date = ref(utcToday()), loading = ref(false), error = ref('')
const overview = ref<Overview>(), trend = ref<UsageRow[]>([]), models = ref<UsageRow[]>([])
const lastUpdated = ref('')
const successRate = computed(() => overview.value?.calls ? `${((1 - overview.value.failed_calls / overview.value.calls) * 100).toFixed(2)}%` : '—')
let generation = 0
async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const [summary, history, ranking] = await Promise.all([insightsApi.overview(date.value), insightsApi.trend({ range: '7d' }), insightsApi.report('model', { range: '7d' })])
    if (current !== generation) return
    overview.value = summary; trend.value = history.items; models.value = ranking.items.slice(0, 5)
    lastUpdated.value = new Date().toLocaleTimeString('zh-CN', { hour12: false })
  } catch (cause) { if (current === generation) error.value = errorMessage(cause) }
  finally { if (current === generation) loading.value = false }
}
onMounted(load)
</script>
<template>
  <div class="page-stack">
    <PageHeader title="经营概览" description="从调用到结算，掌握平台的每一笔增长"><span class="muted">UTC 统计日</span><el-date-picker v-model="date" type="date" value-format="YYYY-MM-DD" :clearable="false" style="width: 150px" @change="load" /><el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="welcome-banner"><div><span class="eyebrow">YOUR BUSINESS AT A GLANCE</span><h2>连接供给，专注运营。</h2><p>在一个工作台管理模型资源、客户与财务。</p></div><RouterLink to="/admin/channels"><el-button type="primary">管理模型供给<el-icon class="el-icon--right"><ArrowRight /></el-icon></el-button></RouterLink></section>
    <section v-loading="loading" class="metric-grid" aria-label="核心经营指标">
      <article class="metric-card"><div class="metric-label">调用次数<el-icon><Connection /></el-icon></div><div class="metric-value">{{ formatNumber(overview?.calls) }}</div><div class="metric-caption">成功率 {{ successRate }}</div></article>
      <article class="metric-card"><div class="metric-label">销售收入 · 元<el-icon><Wallet /></el-icon></div><div class="metric-value accent-value">{{ formatMoney(overview?.cost) }}</div><div class="metric-caption">按客户调用计费金额统计</div></article>
      <article class="metric-card"><div class="metric-label">上游成本 · 元<el-icon><DataAnalysis /></el-icon></div><div class="metric-value">{{ formatMoney(overview?.upstream_cost) }}</div><div class="metric-caption">供应商调用成本</div></article>
      <article class="metric-card"><div class="metric-label">销售利润 · 元<el-icon><TrendCharts /></el-icon></div><div class="metric-value" :class="overview && overview.profit < 0 ? 'danger-text' : 'success-text'">{{ formatMoney(overview?.profit) }}</div><div class="metric-caption">收入减去上游成本</div></article>
    </section>
    <div class="overview-columns"><section v-loading="loading" class="panel"><div class="panel-heading"><div><h2>近 7 天经营趋势</h2><p class="muted">收入、成本与利润 · 元</p></div><RouterLink to="/admin/reports">完整报表 →</RouterLink></div><RevenueChart v-if="trend.length" :rows="trend" /><el-empty v-else description="暂无调用数据，配置渠道和模型后即可开始接入" :image-size="85" /></section><section class="panel pending-panel"><h2>待办事项</h2><p class="muted">实时待处理业务</p><RouterLink to="/admin/orders" class="pending-row"><span><i class="dot amber" />待审核充值</span><strong>{{ formatNumber(overview?.pending_orders) }} <span>→</span></strong></RouterLink><RouterLink to="/admin/settlements" class="pending-row"><span><i class="dot rose" />结算失败</span><strong>{{ formatNumber(overview?.failed_settlements) }} <span>→</span></strong></RouterLink><RouterLink to="/admin/alerts" class="pending-row"><span><i class="dot cyan" />未关闭告警</span><strong>{{ formatNumber(overview?.open_alerts) }} <span>→</span></strong></RouterLink><p class="muted">查看调用记录可定位异常请求及渠道尝试轨迹。</p><RouterLink to="/admin/requests"><el-button style="width: 100%; margin-top: 16px">查看调用记录</el-button></RouterLink></section></div>
    <section class="panel"><div class="panel-heading"><div><h2>热门模型</h2><p class="muted">近 7 天 · 按销售收入排序</p></div><span class="muted">Token 总量 {{ formatNumber(overview?.total_tokens) }} · 选定统计日</span></div><el-table :data="models" v-loading="loading" stripe empty-text="暂无模型调用数据"><el-table-column prop="model" label="平台模型" min-width="220" /><el-table-column label="调用次数" width="140" align="right"><template #default="{ row }">{{ formatNumber(row.calls) }}</template></el-table-column><el-table-column label="Tokens" width="160" align="right"><template #default="{ row }">{{ formatNumber(row.total_tokens) }}</template></el-table-column><el-table-column label="销售收入 / 元" min-width="160" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.cost) }}</span></template></el-table-column><el-table-column label="利润 / 元" min-width="160" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.profit) }}</span></template></el-table-column></el-table><div v-if="lastUpdated" class="updated-at">最后更新 {{ lastUpdated }}</div></section>
  </div>
</template>
<style scoped>
.welcome-banner { border: 1px solid var(--accent-border); border-radius: 11px; background: linear-gradient(110deg, var(--accent-surface), var(--surface-soft) 70%); padding: 26px 28px; display: flex; align-items: center; justify-content: space-between; }.welcome-banner h2 { font-size: 22px; margin-top: 10px; }.welcome-banner p { font-size: 12px; color: var(--text-regular); margin-bottom: 0; }.welcome-banner .eyebrow { font-size: 9px; }.accent-value { color: var(--accent-soft); }.overview-columns { display: grid; grid-template-columns: minmax(0, 2fr) minmax(280px, 1fr); gap: 24px; }.panel-heading p { margin-bottom: 0; }.panel-heading a { font-size: 12px; }.pending-row { display: flex; align-items: center; justify-content: space-between; padding: 22px 0; border-bottom: 1px solid var(--line); font-size: 12px; color: var(--text-regular); }.pending-row strong { font-size: 20px; color: var(--text-primary); font-weight: 500; }.pending-row strong span { font-size: 13px; margin-left: 10px; color: var(--muted); }.pending-panel > .muted { line-height: 1.7; }.dot { display: inline-block; width: 7px; height: 7px; border-radius: 50%; margin-right: 9px; }.amber { background: var(--warning); }.rose { background: var(--danger); }.cyan { background: var(--accent); }.updated-at { text-align: right; color: var(--muted); font-size: 10px; margin-top: 16px; }.metric-value { font-size: clamp(19px, 1.7vw, 30px); }
</style>
