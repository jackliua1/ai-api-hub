<script setup lang="ts">
import { onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { ElMessage } from 'element-plus'
import { Refresh, Search } from '@element-plus/icons-vue'
import { insightsApi, type RequestRow } from '@/api/insights'
import { useServerSort } from '@/composables/serverSort'
import { errorMessage, formatDate, formatMoney, formatNumber } from '@/utils/format'
import ColumnSettings from '@/components/ColumnSettings.vue'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'

const route = useRoute()
const linkedRequest = typeof route.query.request_id === 'string' ? route.query.request_id : ''
const rows = ref<RequestRow[]>([]), total = ref(0), page = ref(1), size = ref(20)
const loading = ref(false), error = ref(''), detail = ref<RequestRow>(), drawer = ref(false)
const filters = reactive({ q: '', request_id: linkedRequest, model: '', status: '', settlement: '', range: linkedRequest ? '' : '7d', user_id: undefined as number | undefined, api_key_id: undefined as number | undefined, provider_id: undefined as number | undefined, channel_id: undefined as number | undefined })
const hiddenColumns = ref<string[]>([])
const requestColumns = [
  { key: 'username', label: '用户' },
  { key: 'model', label: '模型 / 渠道' },
  { key: 'status', label: '结果' },
  { key: 'settlement', label: '结算' },
  { key: 'total_tokens', label: 'Tokens' },
  { key: 'cost', label: '消费' },
  { key: 'latency_ms', label: '耗时' },
]
const { onSortChange, sortParams } = useServerSort(() => { page.value = 1; void load() })
let generation = 0
async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const result = await insightsApi.requests({ ...filters, ...sortParams(), page: page.value, page_size: size.value })
    if (current === generation) { rows.value = result.items; total.value = result.total }
  } catch (cause) { if (current === generation) error.value = errorMessage(cause) }
  finally { if (current === generation) loading.value = false }
}
function search() { page.value = 1; void load() }
function reset() {
  Object.assign(filters, { q: '', request_id: '', model: '', status: '', settlement: '', range: '7d', user_id: undefined, api_key_id: undefined, provider_id: undefined, channel_id: undefined })
  search()
}
function show(row: RequestRow) { detail.value = row; drawer.value = true }
function json(value: unknown) { return value == null ? '暂无记录' : JSON.stringify(value, null, 2) }
async function copy(value: string) {
  try { await navigator.clipboard.writeText(value); ElMessage.success('请求编号已复制') }
  catch { ElMessage.warning('复制失败，请手动选择请求编号复制') }
}
onMounted(load)
</script>
<template>
  <div class="page-stack">
    <PageHeader title="调用检索" description="定位请求归属、渠道尝试与每一笔调用的计费结果"><el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel">
      <el-form class="request-filters" label-position="top" @submit.prevent="search">
        <el-form-item label="关键词"><el-input v-model="filters.q" placeholder="请求编号 / Key 前缀 / 用户名" clearable /></el-form-item>
        <el-form-item label="请求编号"><el-input v-model="filters.request_id" placeholder="精确匹配" clearable /></el-form-item>
        <el-form-item label="平台模型"><el-input v-model="filters.model" placeholder="模型名称" clearable /></el-form-item>
        <el-form-item label="调用结果"><el-select v-model="filters.status"><el-option label="全部结果" value="" /><el-option label="成功" value="ok" /><el-option label="失败" value="error" /></el-select></el-form-item>
        <el-form-item label="结算状态"><el-select v-model="filters.settlement"><el-option label="全部状态" value="" /><el-option label="已结算" value="settled" /><el-option label="结算失败" value="failed" /><el-option label="已处理追缴" value="collected" /><el-option label="已豁免" value="waived" /><el-option label="未结算" value="none" /></el-select></el-form-item>
        <el-form-item label="时间范围"><el-select v-model="filters.range"><el-option label="近 7 天" value="7d" /><el-option label="近 30 天" value="30d" /><el-option label="全部时间" value="" /></el-select></el-form-item>
        <el-form-item v-for="field in (['user_id', 'api_key_id', 'provider_id', 'channel_id'] as const)" :key="field" :label="({ user_id: '用户 ID', api_key_id: 'Key ID', provider_id: '供应商 ID', channel_id: '渠道 ID' })[field]"><el-input-number v-model="filters[field]" :min="1" :precision="0" :controls="false" placeholder="不限" /></el-form-item>
        <div class="filter-actions"><el-button type="primary" native-type="submit" :icon="Search" :loading="loading">查询</el-button><el-button @click="reset">重置</el-button><ColumnSettings v-model="hiddenColumns" storage-key="admin-requests" :columns="requestColumns" /></div>
      </el-form>
      <el-table :data="rows" v-loading="loading" row-key="request_id" stripe empty-text="没有符合条件的调用记录" @sort-change="onSortChange">
        <el-table-column label="请求 / 时间" prop="created_at" min-width="230" show-overflow-tooltip sortable="custom"><template #default="{ row }"><el-button link type="primary" @click="show(row)">{{ row.request_id }}</el-button><div class="muted">{{ formatDate(row.created_at) }}</div></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('username')" prop="username" label="用户" min-width="120" show-overflow-tooltip />
        <el-table-column v-if="!hiddenColumns.includes('model')" label="模型 / 渠道" min-width="180" show-overflow-tooltip><template #default="{ row }"><div>{{ row.model }}</div><div class="muted">{{ row.channel_name || '—' }}</div></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('status')" label="结果" width="120"><template #default="{ row }"><StatusTag :value="row.status" /><div v-if="row.retry_count > 1" class="muted">尝试 {{ row.retry_count }} 次</div></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('settlement')" label="结算" width="125"><template #default="{ row }"><StatusTag :value="row.settlement" /></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('total_tokens')" label="Tokens" prop="total_tokens" min-width="120" align="right" sortable="custom"><template #default="{ row }">{{ formatNumber(row.total_tokens) }}</template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('cost')" label="消费 / 元" prop="cost" min-width="145" align="right" sortable="custom"><template #default="{ row }"><span class="money">{{ formatMoney(row.cost) }}</span></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('latency_ms')" label="耗时" prop="latency_ms" width="105" align="right" sortable="custom"><template #default="{ row }">{{ formatNumber(row.latency_ms) }} ms</template></el-table-column>
        <el-table-column label="操作" width="85" fixed="right"><template #default="{ row }"><el-button link type="primary" @click="show(row)">详情</el-button></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :page-sizes="[20, 50, 100]" :total="total" layout="total, sizes, prev, pager, next" @current-change="load" @size-change="search" /></div>
    </section>
    <el-drawer v-model="drawer" title="调用详情" size="min(720px, 92vw)">
      <template v-if="detail">
        <div class="detail-title"><span class="money">{{ detail.request_id }}</span><el-button size="small" @click="copy(detail.request_id)">复制编号</el-button></div>
        <el-tabs>
          <el-tab-pane label="请求与结算">
            <el-descriptions :column="2" border>
              <el-descriptions-item label="时间" :span="2">{{ formatDate(detail.created_at) }}</el-descriptions-item>
              <el-descriptions-item label="调用结果"><StatusTag :value="detail.status" /></el-descriptions-item><el-descriptions-item label="结算状态"><StatusTag :value="detail.settlement" /></el-descriptions-item>
              <el-descriptions-item label="用户">{{ detail.username }} #{{ detail.user_id }}</el-descriptions-item><el-descriptions-item label="API Key">{{ detail.key_name || detail.key_prefix || '—' }}</el-descriptions-item>
              <el-descriptions-item label="平台模型">{{ detail.model }}</el-descriptions-item><el-descriptions-item label="上游模型">{{ detail.upstream_model || '—' }}</el-descriptions-item>
              <el-descriptions-item label="供应商">{{ detail.provider_name || '—' }}</el-descriptions-item><el-descriptions-item label="渠道">{{ detail.channel_name || '—' }}</el-descriptions-item>
              <el-descriptions-item label="输入 Tokens">{{ formatNumber(detail.prompt_tokens) }}</el-descriptions-item><el-descriptions-item label="输出 Tokens">{{ formatNumber(detail.completion_tokens) }}</el-descriptions-item>
              <el-descriptions-item label="销售收入 / 元">{{ formatMoney(detail.cost) }}</el-descriptions-item><el-descriptions-item label="上游成本 / 元">{{ formatMoney(detail.upstream_cost) }}</el-descriptions-item>
              <el-descriptions-item label="利润 / 元">{{ formatMoney(detail.profit) }}</el-descriptions-item><el-descriptions-item label="价格倍率">{{ detail.price_multiplier }}×</el-descriptions-item>
              <el-descriptions-item label="尝试次数">{{ detail.retry_count }}</el-descriptions-item><el-descriptions-item label="耗时">{{ detail.latency_ms }} ms</el-descriptions-item>
              <el-descriptions-item label="调用方式">{{ detail.stream ? '流式' : '非流式' }}</el-descriptions-item><el-descriptions-item label="用量来源">{{ detail.usage_source || '—' }}</el-descriptions-item>
              <el-descriptions-item label="规则标签">{{ detail.rule_label || '—' }}</el-descriptions-item><el-descriptions-item label="结束原因">{{ detail.finish_reason || '—' }}</el-descriptions-item>
              <el-descriptions-item label="客户端 IP" :span="2">{{ detail.client_ip || '—' }}</el-descriptions-item>
            </el-descriptions>
            <el-alert v-if="detail.error_msg" :title="detail.error_msg" type="error" :closable="false" show-icon style="margin-top: 20px" />
          </el-tab-pane>
          <el-tab-pane label="渠道尝试轨迹"><pre class="json-block">{{ json(detail.attempts) }}</pre></el-tab-pane>
          <el-tab-pane label="计费快照"><pre class="json-block">{{ json(detail.price_snapshot) }}</pre></el-tab-pane>
        </el-tabs>
      </template>
    </el-drawer>
  </div>
</template>
<style scoped>
.request-filters { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 0 16px; margin-bottom: 20px; }.request-filters :deep(.el-input-number) { width: 100%; }.filter-actions { display: flex; align-items: center; padding-top: 12px; }.detail-title { display: flex; align-items: center; justify-content: space-between; gap: 14px; margin-bottom: 22px; overflow-wrap: anywhere; }
</style>
