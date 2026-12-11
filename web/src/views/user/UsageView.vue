<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Download, Refresh } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import type { ApiKey, UserRequestRow, UserUsageRow } from '@/api/types'
import { userApi } from '@/api/user'
import ErrorState from '@/components/ErrorState.vue'
import PageHeader from '@/components/PageHeader.vue'
import StatusTag from '@/components/StatusTag.vue'
import UserUsageChart from '@/components/user/UserUsageChart.vue'
import { downloadBlob, errorMessage, formatDate, formatMoney, formatNumber } from '@/utils/format'
import { padUtcDailyUsage, sortUsageRows, sumUsage, usageGroupLabel, type UsageGroup, type UsageRange } from '@/utils/user-metrics'

const range = ref<UsageRange>('7d')
const group = ref<UsageGroup>('day')
// “全部”不传 range 参数（后端缺省即全部时间）。
const rangeText = computed(() => range.value === '7d' ? '近 7 日' : range.value === '30d' ? '近 30 日' : '全部时间')
const usageRows = ref<UserUsageRow[]>([]), usageLoading = ref(false), usageError = ref('')
const usageGroupPage = ref(1), usageGroupPageSize = 20
const keys = ref<ApiKey[]>([]), keysLoading = ref(false), keysError = ref('')
const requests = ref<UserRequestRow[]>([]), requestTotal = ref(0), requestPage = ref(1), requestPageSize = ref(20)
const requestsLoading = ref(false), requestsError = ref('')
const keyFilter = ref(''), modelFilter = ref(''), statusFilter = ref<'' | 'ok' | 'error'>('')
const exportLoading = ref(false)
let active = true, usageGeneration = 0, keyGeneration = 0, requestGeneration = 0

const displayUsageRows = computed(() => {
  const rows = sortUsageRows(usageRows.value, group.value)
  // “全部时间”没有固定窗口，不做按日补零。
  return group.value === 'day' && range.value !== 'all' ? padUtcDailyUsage(rows, range.value) : rows
})
const chartRows = computed(() => group.value === 'day' ? displayUsageRows.value : displayUsageRows.value.slice(0, 24))
const pagedUsageRows = computed(() => {
  if (group.value === 'day') return displayUsageRows.value
  const start = (usageGroupPage.value - 1) * usageGroupPageSize
  return displayUsageRows.value.slice(start, start + usageGroupPageSize)
})
const usageTotalCalls = computed(() => sumUsage(usageRows.value, 'calls'))
const usageTotalTokens = computed(() => sumUsage(usageRows.value, 'total_tokens'))
const usageTotalCost = computed(() => sumUsage(usageRows.value, 'cost'))
const keyLabel = (row: ApiKey) => `${row.name || '未命名密钥'} · ${row.key_prefix || `#${row.id}`}`
const requestKeyLabel = (row: UserRequestRow) => row.key_name || row.key_prefix || (row.api_key_id == null ? '—' : `Key #${row.api_key_id}`)

async function loadUsage() {
  const current = ++usageGeneration
  usageLoading.value = true; usageError.value = ''
  try {
    const result = await userApi.usage({ ...(range.value !== 'all' ? { range: range.value } : {}), group: group.value })
    if (!active || current !== usageGeneration) return
    usageRows.value = result.items
    usageGroupPage.value = 1
  } catch (cause) {
    if (active && current === usageGeneration) usageError.value = errorMessage(cause)
  } finally {
    if (active && current === usageGeneration) usageLoading.value = false
  }
}
async function loadKeys() {
  const current = ++keyGeneration
  keysLoading.value = true; keysError.value = ''
  try {
    const result = await userApi.keys({ page: 1, page_size: 100 })
    if (!active || current !== keyGeneration) return
    keys.value = result.items
  } catch (cause) {
    if (active && current === keyGeneration) keysError.value = errorMessage(cause)
  } finally {
    if (active && current === keyGeneration) keysLoading.value = false
  }
}
async function loadRequests() {
  const current = ++requestGeneration
  requestsLoading.value = true; requestsError.value = ''
  const params: Record<string, unknown> = { page: requestPage.value, page_size: requestPageSize.value }
  if (range.value !== 'all') params.range = range.value
  if (keyFilter.value) params.api_key_id = Number(keyFilter.value)
  if (modelFilter.value.trim()) params.model = modelFilter.value.trim()
  if (statusFilter.value) params.status = statusFilter.value
  try {
    const result = await userApi.requests(params)
    if (!active || current !== requestGeneration) return
    requests.value = result.items
    requestTotal.value = result.total
  } catch (cause) {
    if (active && current === requestGeneration) requestsError.value = errorMessage(cause)
  } finally {
    if (active && current === requestGeneration) requestsLoading.value = false
  }
}
function updateRange(value: UsageRange) {
  range.value = value
  requestPage.value = 1
  void loadUsage()
  void loadRequests()
}
function updateGroup(value: UsageGroup) { group.value = value; usageGroupPage.value = 1; void loadUsage() }
function applyRequestFilters() { requestPage.value = 1; void loadRequests() }
function updateRequestPage() { void loadRequests() }
function updateRequestPageSize() { requestPage.value = 1; void loadRequests() }
function usageLabel(row: UserUsageRow) { return usageGroupLabel(row, group.value) }
async function exportUsage() {
  if (exportLoading.value) return
  exportLoading.value = true
  try {
    const blob = await userApi.exportData('usage', range.value)
    if (!active) return
    downloadBlob(blob, `usage-daily-${range.value}.csv`)
    ElMessage.success('已导出按日汇总 CSV')
  } catch (cause) {
    if (active) ElMessage.error(errorMessage(cause))
  } finally {
    if (active) exportLoading.value = false
  }
}

watch(range, () => { usageGroupPage.value = 1 })
onMounted(() => { void loadUsage(); void loadKeys(); void loadRequests() })
onBeforeUnmount(() => { active = false; usageGeneration++; keyGeneration++; requestGeneration++ })
</script>

<template>
  <div class="page-stack usage-page">
    <PageHeader title="用量分析" description="按日、模型或密钥查看消费与 Token 用量；请求明细由服务端筛选">
      <el-select :model-value="range" aria-label="统计范围" style="width: 140px" @update:model-value="updateRange"><el-option label="近 7 日" value="7d" /><el-option label="近 30 日" value="30d" /><el-option label="全部" value="all" /></el-select>
      <el-button :icon="Refresh" :loading="usageLoading || requestsLoading" @click="() => { void loadUsage(); void loadRequests(); void loadKeys() }">刷新</el-button>
    </PageHeader>

    <section class="metric-grid usage-metrics" aria-label="统计汇总" :aria-busy="usageLoading">
      <article class="metric-card"><div class="metric-label">请求数</div><div class="metric-value">{{ formatNumber(usageTotalCalls) }}</div><div class="metric-caption">{{ rangeText }} · 所有状态</div></article>
      <article class="metric-card"><div class="metric-label">Tokens</div><div class="metric-value">{{ formatNumber(usageTotalTokens) }}</div><div class="metric-caption">按平台用量汇总</div></article>
      <article class="metric-card"><div class="metric-label">消费金额</div><div class="metric-value usage-cost">{{ formatMoney(usageTotalCost) }}</div><div class="metric-caption">仅统计用户侧实际消费</div></article>
    </section>

    <section class="panel usage-chart-panel" aria-label="用量分组图表">
      <div class="panel-heading"><div><h2>消费趋势与分组</h2><p class="muted">图表只展示用户消费，不包含后台成本或利润</p></div><div class="usage-controls"><el-radio-group :model-value="group" aria-label="用量分组" @update:model-value="updateGroup"><el-radio-button label="day">按日</el-radio-button><el-radio-button label="model">按模型</el-radio-button><el-radio-button label="key">按密钥</el-radio-button></el-radio-group><el-button :icon="Download" :loading="exportLoading" :disabled="usageLoading" @click="exportUsage">导出按日汇总 CSV</el-button></div></div>
      <p class="muted export-note">导出内容为按日汇总，当前选择范围：{{ rangeText }}。</p>
      <ErrorState v-if="usageError" :message="usageError" @retry="loadUsage" />
      <div v-else-if="usageLoading && !usageRows.length" class="panel-placeholder" role="status">正在加载用量数据…</div>
      <el-empty v-else-if="!usageRows.length" description="当前范围暂无用量数据" :image-size="75" />
      <div v-else v-loading="usageLoading"><UserUsageChart :rows="chartRows" :group="group" /></div>
    </section>

    <section class="panel aggregate-table" aria-label="分组汇总表" :aria-busy="usageLoading">
      <div class="panel-heading"><div><h2>{{ group === 'day' ? '每日汇总' : group === 'model' ? '模型汇总' : '密钥汇总' }}</h2><p class="muted">{{ displayUsageRows.length }} 条汇总记录</p></div></div>
      <ErrorState v-if="usageError" :message="usageError" @retry="loadUsage" />
      <el-table v-else :data="pagedUsageRows" v-loading="usageLoading" empty-text="暂无汇总数据">
        <el-table-column :label="group === 'day' ? 'UTC 日期' : group === 'model' ? '模型' : '密钥'" min-width="190"><template #default="{ row }">{{ usageLabel(row) }}</template></el-table-column>
        <el-table-column label="调用次数" min-width="130" align="right"><template #default="{ row }">{{ formatNumber(row.calls) }}</template></el-table-column>
        <el-table-column label="Tokens" min-width="150" align="right"><template #default="{ row }">{{ formatNumber(row.total_tokens) }}</template></el-table-column>
        <el-table-column label="消费 / 元" min-width="150" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.cost) }}</span></template></el-table-column>
      </el-table>
      <div v-if="group !== 'day' && displayUsageRows.length > usageGroupPageSize" class="table-footer"><el-pagination v-model:current-page="usageGroupPage" :page-size="usageGroupPageSize" :total="displayUsageRows.length" layout="total, prev, pager, next" /></div>
    </section>

    <section class="panel requests-panel" aria-label="请求明细" :aria-busy="requestsLoading">
      <div class="panel-heading"><div><h2>请求明细</h2><p class="muted">模型、密钥、状态与时间范围由服务端精确筛选</p></div></div>
      <div class="toolbar request-filters">
        <label class="filter-field"><span>密钥</span><el-select v-model="keyFilter" clearable filterable :loading="keysLoading" placeholder="全部密钥" @change="applyRequestFilters"><el-option v-for="key in keys" :key="key.id" :label="keyLabel(key)" :value="String(key.id)" /></el-select></label>
        <label class="filter-field"><span>模型</span><el-input v-model="modelFilter" clearable placeholder="模型精确匹配" @change="applyRequestFilters" @clear="applyRequestFilters" /></label>
        <label class="filter-field"><span>状态</span><el-select v-model="statusFilter" clearable placeholder="全部状态" @change="applyRequestFilters"><el-option label="成功" value="ok" /><el-option label="失败" value="error" /></el-select></label>
        <label class="filter-field"><span>范围</span><el-select :model-value="range" @update:model-value="updateRange"><el-option label="近 7 日" value="7d" /><el-option label="近 30 日" value="30d" /><el-option label="全部" value="all" /></el-select></label>
      </div>
      <ErrorState v-if="keysError" :message="keysError" @retry="loadKeys" />
      <ErrorState v-if="requestsError" :message="requestsError" @retry="loadRequests" />
      <el-table v-if="!requestsError" :data="requests" v-loading="requestsLoading" row-key="request_id" empty-text="没有符合筛选条件的请求">
        <el-table-column label="时间" min-width="170"><template #default="{ row }">{{ formatDate(row.created_at) }}</template></el-table-column>
        <el-table-column prop="request_id" label="请求 ID" min-width="180" show-overflow-tooltip />
        <el-table-column prop="model" label="模型" min-width="155" />
        <el-table-column label="密钥" min-width="145"><template #default="{ row }">{{ requestKeyLabel(row) }}</template></el-table-column>
        <el-table-column label="Tokens" min-width="130" align="right"><template #default="{ row }">{{ formatNumber(row.total_tokens) }}</template></el-table-column>
        <el-table-column label="消费 / 元" min-width="140" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.cost) }}</span></template></el-table-column>
        <el-table-column label="计费倍率" min-width="135"><template #default="{ row }"><span v-if="row.price_multiplier != null" class="money">×{{ row.price_multiplier }}<template v-if="row.rule_label"> · {{ row.rule_label }}</template></span><span v-else class="muted">—</span></template></el-table-column>
        <el-table-column label="状态" min-width="145"><template #default="{ row }"><StatusTag :value="row.status" /><el-tag v-if="row.retry_count > 1" type="warning" effect="plain" size="small" class="retry-tag">重试 ×{{ row.retry_count }}</el-tag></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="requestPage" v-model:page-size="requestPageSize" :total="requestTotal" :page-sizes="[20, 50, 100]" :disabled="requestsLoading" layout="total, sizes, prev, pager, next" @current-change="updateRequestPage" @size-change="updateRequestPageSize" /></div>
    </section>
  </div>
</template>

<style scoped>
.usage-page { gap: 20px; }.usage-metrics { grid-template-columns: repeat(3, minmax(0, 1fr)); }.metric-value { font-size: clamp(21px, 2vw, 29px); }.usage-cost { color: var(--accent-soft); }
.panel-heading p { margin: 5px 0 0; }.usage-controls { display: flex; align-items: center; justify-content: flex-end; flex-wrap: wrap; gap: 10px; }.export-note { font-size: 11px; margin: -7px 0 12px; }.panel-placeholder { padding: 42px 18px; color: var(--muted); text-align: center; font-size: 13px; }.aggregate-table :deep(.el-table), .requests-panel :deep(.el-table) { width: 100%; }.retry-tag { margin-left: 6px; }
.request-filters { display: grid; grid-template-columns: repeat(4, minmax(150px, 1fr)); align-items: end; margin: 0 0 16px; }.filter-field { display: grid; gap: 6px; color: var(--muted); font-size: 11px; }.table-footer { display: flex; justify-content: flex-end; margin-top: 18px; overflow-x: auto; }
@media (max-width: 1000px) { .usage-page :deep(.page-header) { align-items: flex-start; flex-direction: column; }.request-filters { grid-template-columns: repeat(2, minmax(180px, 1fr)); } }
@media (max-width: 680px) { .usage-metrics { grid-template-columns: 1fr; }.usage-controls { justify-content: flex-start; }.usage-controls :deep(.el-radio-group) { flex-wrap: wrap; }.request-filters { grid-template-columns: 1fr; }.panel-heading { align-items: flex-start; flex-direction: column; } }
</style>
