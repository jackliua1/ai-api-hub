<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { Download, Refresh } from '@element-plus/icons-vue'
import { insightsApi, dimensionLabel, type Dimension, type UsageRow } from '@/api/insights'
import { downloadBlob, errorMessage, formatMoney, formatNumber, utcToday } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import RevenueChart from '@/components/RevenueChart.vue'

const dimension = ref<Dimension>('model'), period = ref('7d'), date = ref(utcToday())
const rows = ref<UsageRow[]>([]), trend = ref<UsageRow[]>([]), loading = ref(false), exporting = ref(false), error = ref('')
const page = ref(1), size = ref(20), query = ref('')
const dimensions: { label: string; value: Dimension }[] = [{ label: '按模型', value: 'model' }, { label: '按用户', value: 'user' }, { label: '按供应商', value: 'provider' }, { label: '按渠道', value: 'channel' }, { label: '按 Key', value: 'key' }]
const filtered = computed(() => rows.value.filter(row => dimensionLabel(row, dimension.value).toLowerCase().includes(query.value.toLowerCase())))
const visible = computed(() => filtered.value.slice((page.value - 1) * size.value, page.value * size.value))
let generation = 0
async function load() {
  const current = ++generation
  const params = period.value === 'date' ? { date: date.value } : { range: period.value }
  loading.value = true; error.value = ''; page.value = 1
  try {
    const [result, history] = await Promise.all([insightsApi.report(dimension.value, params), insightsApi.trend(params)])
    if (current === generation) { rows.value = result.items; trend.value = history.items }
  } catch (cause) { if (current === generation) error.value = errorMessage(cause) }
  finally { if (current === generation) loading.value = false }
}
async function exportCSV() {
  if (exporting.value || period.value !== 'date') return
  exporting.value = true
  try { downloadBlob(await insightsApi.export(date.value), `model-stats-${date.value}.csv`); ElMessage.success('汇总文件已下载') }
  catch (cause) { ElMessage.error(errorMessage(cause)) }
  finally { exporting.value = false }
}
onMounted(load)
</script>
<template>
  <div class="page-stack">
    <PageHeader title="经营报表" description="按模型、客户与供给渠道分析调用收入和成本"><el-tooltip :disabled="period === 'date'" content="选择单日后可导出该日的模型汇总 CSV"><span><el-button :icon="Download" :disabled="period !== 'date'" :loading="exporting" @click="exportCSV">导出模型汇总</el-button></span></el-tooltip><el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel">
      <div class="toolbar"><el-select v-model="period" aria-label="统计范围" @change="load"><el-option label="近 7 天" value="7d" /><el-option label="近 30 天" value="30d" /><el-option label="单日（UTC）" value="date" /></el-select><el-date-picker v-if="period === 'date'" v-model="date" aria-label="统计日期" type="date" value-format="YYYY-MM-DD" :clearable="false" @change="load" /><span class="muted">金额单位：元 · 报表为调用计费汇总，不代表实际到账</span></div>
      <RevenueChart v-if="trend.length" :rows="trend" /><el-empty v-else v-loading="loading" description="所选期间暂无调用数据" :image-size="75" />
    </section>
    <section class="panel">
      <el-tabs v-model="dimension" @tab-change="load"><el-tab-pane v-for="item in dimensions" :key="item.value" :name="item.value" :label="item.label" /></el-tabs>
      <div class="toolbar"><el-input v-model="query" clearable placeholder="筛选当前报表名称" @input="page = 1" /><span class="muted">按销售收入排序，最多展示 500 个维度</span></div>
      <el-table :data="visible" v-loading="loading" stripe empty-text="暂无汇总记录">
        <el-table-column label="统计对象" min-width="210"><template #default="{ row }">{{ dimensionLabel(row, dimension) }}</template></el-table-column>
        <el-table-column label="调用 / 失败" width="130" align="right"><template #default="{ row }">{{ formatNumber(row.calls) }} / <span :class="row.failed_calls ? 'danger-text' : 'muted'">{{ formatNumber(row.failed_calls) }}</span></template></el-table-column>
        <el-table-column label="输入 Tokens" min-width="125" align="right"><template #default="{ row }">{{ formatNumber(row.prompt_tokens) }}</template></el-table-column>
        <el-table-column label="输出 Tokens" min-width="125" align="right"><template #default="{ row }">{{ formatNumber(row.completion_tokens) }}</template></el-table-column>
        <el-table-column label="销售收入 / 元" min-width="155" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.cost) }}</span></template></el-table-column>
        <el-table-column label="上游成本 / 元" min-width="155" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.upstream_cost) }}</span></template></el-table-column>
        <el-table-column label="利润 / 元" min-width="155" align="right"><template #default="{ row }"><span class="money" :class="row.profit < 0 ? 'danger-text' : 'success-text'">{{ formatMoney(row.profit) }}</span></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :page-sizes="[20, 50, 100]" :total="filtered.length" layout="total, sizes, prev, pager, next" @size-change="page = 1" /></div>
    </section>
  </div>
</template>
