<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import type { PublicPrice, PublicPriceRule } from '@/api/types'
import { publicApi } from '@/api/public'
import ErrorState from '@/components/ErrorState.vue'
import PageHeader from '@/components/PageHeader.vue'
import StatusTag from '@/components/StatusTag.vue'
import { errorMessage, formatMoney } from '@/utils/format'
import { pricePerMillionTokens } from '@/utils/user-metrics'

const rows = ref<PublicPrice[]>([]), loading = ref(false), error = ref('')
const page = ref(1), pageSize = 20
let active = true, generation = 0
const onSaleRows = computed(() => rows.value.filter(row => row.status === 'on').slice(0, 100))
const visibleRows = computed(() => onSaleRows.value.slice((page.value - 1) * pageSize, page.value * pageSize))

async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const result = await publicApi.prices()
    if (!active || current !== generation) return
    rows.value = result.items
    page.value = 1
  } catch (cause) {
    if (active && current === generation) error.value = errorMessage(cause)
  } finally {
    if (active && current === generation) loading.value = false
  }
}
function formatOneYuan(price: number | null | undefined) {
  const amount = pricePerMillionTokens(price)
  return amount == null ? '—' : `${amount.toFixed(3)}M`
}
function ruleTime(rule: PublicPriceRule) { return `${rule.start_time || '—'}–${rule.end_time || '—'} UTC` }
function ruleWeekdays(rule: PublicPriceRule) {
  if (!rule.weekdays?.length) return '每日'
  const days = ['一', '二', '三', '四', '五', '六', '日']
  return [...new Set(rule.weekdays)].filter(day => day >= 1 && day <= 7).sort((a, b) => a - b).map(day => `周${days[day - 1]}`).join('、') || '—'
}
function utcDatePart(value: string | null) {
  if (!value) return '不限'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value.slice(0, 10) : date.toISOString().slice(0, 10)
}
function ruleDate(rule: PublicPriceRule) {
  if (!rule.effective_from && !rule.effective_to) return '长期有效'
  return `${utcDatePart(rule.effective_from)} 至 ${utcDatePart(rule.effective_to)}`
}
onMounted(load)
onBeforeUnmount(() => { active = false; generation++ })
</script>

<template>
  <div class="page-stack prices-page">
    <PageHeader title="价格表" description="仅展示当前在售模型；单价单位为元 / 百万 tokens，价格与时段倍率以服务端实时数据为准">
      <el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
    </PageHeader>

    <el-alert title="时段倍率以 UTC 时间判定。每元可用量按单价倒数展示；零价不计算倒数。" type="info" :closable="false" show-icon />
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel" aria-label="在售模型价格" :aria-busy="loading">
      <div class="panel-heading"><div><h2>在售模型</h2><p class="muted">{{ onSaleRows.length }} 个模型 · 输入 / 输出单价均为元 / 百万 tokens</p></div></div>
      <div v-if="loading && !rows.length && !error" class="panel-placeholder" role="status">正在读取价格信息…</div>
      <el-empty v-else-if="!error && !loading && !onSaleRows.length" description="当前没有在售模型" :image-size="78" />
      <el-table v-else-if="!error && onSaleRows.length" :data="visibleRows" v-loading="loading" row-key="model" empty-text="当前没有在售模型">
        <el-table-column prop="model" label="模型" min-width="180"><template #default="{ row }"><span class="model-name">{{ row.model }}</span></template></el-table-column>
        <el-table-column label="说明" min-width="210"><template #default="{ row }">{{ row.description || '—' }}</template></el-table-column>
        <el-table-column label="输入单价" min-width="170" align="right"><template #default="{ row }"><strong class="money">{{ formatMoney(row.input_sale) }}</strong><small class="price-hint">1 元 ≈ {{ formatOneYuan(row.input_sale) }} tokens</small></template></el-table-column>
        <el-table-column label="输出单价" min-width="170" align="right"><template #default="{ row }"><strong class="money">{{ formatMoney(row.output_sale) }}</strong><small class="price-hint">1 元 ≈ {{ formatOneYuan(row.output_sale) }} tokens</small></template></el-table-column>
        <el-table-column label="当前倍率" min-width="120" align="center"><template #default="{ row }"><span v-if="row.price_multiplier != null" class="multiplier">×{{ row.price_multiplier }}</span><span v-else class="muted">—</span></template></el-table-column>
        <el-table-column label="在售规则（UTC）" min-width="290">
          <template #default="{ row }">
            <div v-if="row.rules?.length" class="rule-list">
              <div v-for="rule in row.rules" :key="rule.id" class="rule-item"><strong>{{ rule.label || '时段倍率' }} ×{{ rule.sale_multiplier }}</strong><span>{{ ruleTime(rule) }} · {{ ruleWeekdays(rule) }}</span><small>{{ ruleDate(rule) }}</small></div>
            </div>
            <span v-else class="muted">无时段规则</span>
          </template>
        </el-table-column>
        <el-table-column label="状态" width="95"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
      </el-table>
      <div v-if="onSaleRows.length > pageSize" class="table-footer"><el-pagination v-model:current-page="page" :page-size="pageSize" :total="onSaleRows.length" layout="total, prev, pager, next" /></div>
      <p class="price-footnote">价格均来自公开价格接口；模型说明、销售倍率及有效日期不会在前端写死。</p>
    </section>
  </div>
</template>

<style scoped>
.prices-page { gap: 20px; }.panel-heading p { margin: 5px 0 0; }.model-name { font: 13px Consolas, monospace; font-weight: 600; }.price-hint { display: block; margin-top: 3px; color: var(--muted); font-size: 10px; white-space: nowrap; }.multiplier { font: 12px Consolas, monospace; color: var(--warning); }.rule-list { display: grid; gap: 8px; }.rule-item { display: grid; gap: 3px; line-height: 1.5; }.rule-item strong { color: var(--text-primary); font-size: 11px; }.rule-item span, .rule-item small { color: var(--muted); font-size: 10px; }.price-footnote { color: var(--muted); font-size: 11px; margin: 14px 0 0; }.table-footer { display: flex; justify-content: flex-end; margin-top: 18px; }
</style>
