<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { Download, Refresh } from '@element-plus/icons-vue'
import { userApi } from '@/api/user'
import type { UserTransaction } from '@/api/types'
import { downloadBlob, errorMessage, formatDate, formatMoney } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'

const rows = ref<UserTransaction[]>([]), total = ref(0), page = ref(1), size = ref(20)
const filters = reactive({ type: '' as '' | 'recharge' | 'consume' | 'adjust', range: '7d' as '7d' | '30d' })
const loading = ref(false), error = ref(''), exporting = ref(false), exportError = ref('')
let active = true, generation = 0

async function load() {
  const current = ++generation
  loading.value = true
  error.value = ''
  try {
    const result = await userApi.transactions({
      ...(filters.type ? { type: filters.type } : {}),
      range: filters.range,
      page: page.value,
      page_size: size.value,
    })
    if (!active || current !== generation) return
    rows.value = result.items
    total.value = result.total
  } catch (cause) {
    if (active && current === generation) error.value = errorMessage(cause)
  } finally {
    if (active && current === generation) loading.value = false
  }
}

function search() { page.value = 1; void load() }
function signedAmount(amount: number) { return `${amount < 0 ? '−' : '+'}${formatMoney(Math.abs(amount))}` }

async function exportCsv() {
  if (exporting.value) return
  const range = filters.range
  exporting.value = true
  exportError.value = ''
  try {
    const blob = await userApi.exportData('transactions', range)
    if (active) downloadBlob(blob, `transactions-${range}.csv`)
  } catch (cause) {
    if (active) exportError.value = errorMessage(cause)
  } finally {
    if (active) exporting.value = false
  }
}

onMounted(load)
onBeforeUnmount(() => { active = false; generation++ })
</script>

<template>
  <div class="page-stack user-transactions-page">
    <PageHeader title="余额流水" description="余额变动记录只增不改，每笔交易后的余额可用于核对账目">
      <el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
      <el-button :icon="Download" :loading="exporting" :disabled="exporting" @click="exportCsv">导出 CSV</el-button>
    </PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <div v-if="exportError" role="alert" class="transaction-export-error"><span>导出失败：{{ exportError }}</span><el-button size="small" :loading="exporting" :disabled="exporting" @click="exportCsv">重试导出</el-button></div>
    <section class="panel" aria-label="余额流水列表" :aria-busy="loading">
      <form class="toolbar transaction-filters" @submit.prevent="search">
        <div class="transaction-filter"><label for="transaction-type">流水类型</label><el-select id="transaction-type" v-model="filters.type" aria-label="流水类型" @change="search"><el-option label="全部类型" value="" /><el-option label="充值" value="recharge" /><el-option label="消费" value="consume" /><el-option label="调整" value="adjust" /></el-select></div>
        <div class="transaction-filter"><label for="transaction-range">时间范围</label><el-select id="transaction-range" v-model="filters.range" :disabled="exporting" aria-label="流水时间范围" @change="search"><el-option label="近 7 天" value="7d" /><el-option label="近 30 天" value="30d" /></el-select></div>
        <p class="muted export-scope">导出范围：当前所选{{ filters.range === '7d' ? '近 7 天' : '近 30 天' }}的全部类型，最多最新 5000 条；不受类型筛选和当前分页影响。</p>
      </form>
      <el-table :data="rows" v-loading="loading" row-key="id" empty-text="所选时间范围内暂无符合条件的流水">
        <el-table-column label="时间" min-width="185"><template #default="{ row }">{{ formatDate(row.created_at) }}</template></el-table-column>
        <el-table-column label="类型" width="100"><template #default="{ row }"><StatusTag :value="row.type" /></template></el-table-column>
        <el-table-column label="关联订单 / 请求" min-width="220">
          <template #default="{ row }">
            <div v-if="row.order_no || row.order_id != null" class="transaction-reference">订单 {{ row.order_no || `#${row.order_id}` }}</div>
            <div v-if="row.request_id || row.usage_log_id != null" class="transaction-reference">{{ row.request_id || `用量记录 #${row.usage_log_id}` }}</div>
            <span v-if="!row.order_no && row.order_id == null && !row.request_id && row.usage_log_id == null" class="muted">—</span>
          </template>
        </el-table-column>
        <el-table-column label="变动金额 / 元" min-width="170" align="right"><template #default="{ row }"><span class="money" :class="row.amount < 0 ? 'danger-text' : 'success-text'">{{ signedAmount(row.amount) }}</span></template></el-table-column>
        <el-table-column label="交易后余额 / 元" min-width="180" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.balance_after) }}</span></template></el-table-column>
        <el-table-column label="备注" min-width="200"><template #default="{ row }"><span class="transaction-remark">{{ row.remark || '—' }}</span></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :disabled="loading" :total="total" :page-sizes="[20, 50, 100]" layout="total, sizes, prev, pager, next" @current-change="load" @size-change="search" /></div>
    </section>
  </div>
</template>

<style scoped>
.transaction-filter { display: grid; gap: 8px; }
.transaction-filter label { color: var(--text-regular); font-size: 12px; }
.transaction-filters { align-items: flex-end; gap: 16px; }
.export-scope { max-width: 460px; margin: 0 0 3px auto; line-height: 1.8; }
.transaction-reference { font: 12px/1.8 Consolas, monospace; overflow-wrap: anywhere; }
.transaction-remark { font-size: 12px; overflow-wrap: anywhere; }
.transaction-export-error { display: flex; align-items: center; justify-content: space-between; gap: 16px; border: 1px solid var(--danger-border); border-radius: 8px; padding: 14px 18px; background: var(--danger-surface); color: var(--danger); font-size: 13px; }
@media (max-width: 900px) { .export-scope { max-width: none; width: 100%; margin-left: 0; } }
@media (max-width: 680px) { .user-transactions-page :deep(.page-header) { align-items: flex-start; flex-direction: column; gap: 16px; } .table-footer { overflow-x: auto; justify-content: flex-start; } }
</style>
