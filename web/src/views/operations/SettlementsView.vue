<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { operationsApi, type CollectResult, type SettlementRow } from '@/api/operations'
import { useServerSort } from '@/composables/serverSort'
import { errorMessage, formatDate, formatMoney } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'

const rows = ref<SettlementRow[]>([]), total = ref(0), page = ref(1), size = ref(20), status = ref('failed')
const { onSortChange, sortParams } = useServerSort(() => { page.value = 1; void load() })
const loading = ref(false), error = ref(''), busy = ref(false), drawer = ref(false), detail = ref<SettlementRow>()
const dialog = ref(false), kind = ref<'collect' | 'waive'>('collect'), target = ref<SettlementRow>(), reason = ref('')
const result = ref<CollectResult>(), resultDialog = ref(false)
let generation = 0
async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const response = await operationsApi.settlements({ status: status.value, ...sortParams(), page: page.value, page_size: size.value })
    if (current !== generation) return
    rows.value = response.items; total.value = response.total
    const fresh = rows.value.find(row => row.id === detail.value?.id)
    if (fresh) detail.value = fresh
  } catch (cause) { if (current === generation) error.value = errorMessage(cause) }
  finally { if (current === generation) loading.value = false }
}
function search() { page.value = 1; void load() }
function show(row: SettlementRow) { detail.value = row; drawer.value = true }
function open(row: SettlementRow, action: 'collect' | 'waive') {
  if (busy.value || row.settlement !== 'failed') return
  target.value = row; kind.value = action; reason.value = ''; dialog.value = true
}
async function submit() {
  const row = target.value
  if (busy.value || !row || row.settlement !== 'failed') return
  if (kind.value === 'waive' && !reason.value.trim()) { ElMessage.warning('请填写豁免原因'); return }
  busy.value = true
  try {
    if (kind.value === 'collect') {
      result.value = await operationsApi.collectSettlement(row.id)
      resultDialog.value = true
    } else {
      await operationsApi.waiveSettlement(row.id, reason.value.trim())
      ElMessage.success('本条欠费已豁免')
    }
    if (detail.value?.id === row.id) detail.value = { ...detail.value, settlement: kind.value === 'collect' ? 'collected' : 'waived' }
    dialog.value = false
    await load()
  } catch (cause) {
    ElMessage.error(`${errorMessage(cause)}；请核对最新结算状态后再操作`)
    dialog.value = false
    await load()
  } finally { busy.value = false }
}
onMounted(load)
</script>
<template>
  <div class="page-stack">
    <PageHeader title="结算处理" description="核对结算失败记录，按实际余额追缴或填写原因豁免"><el-button :icon="Refresh" :loading="loading" :disabled="busy" @click="load">刷新</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel">
      <div class="toolbar"><el-select v-model="status" aria-label="结算状态" @change="search"><el-option label="结算失败" value="failed" /><el-option label="已处理追缴" value="collected" /><el-option label="已豁免" value="waived" /><el-option label="全部结算（含正常）" value="all" /></el-select><el-button type="primary" :icon="Search" :loading="loading" @click="search">查询</el-button><span class="muted">调用结果与结算状态分别记录，处理前请核对请求详情。</span></div>
      <el-table :data="rows" v-loading="loading" row-key="id" stripe empty-text="没有符合条件的结算记录" @sort-change="onSortChange">
        <el-table-column label="请求 / 时间" prop="created_at" min-width="230" sortable="custom"><template #default="{ row }"><el-button type="primary" link @click="show(row)">{{ row.request_id }}</el-button><div class="muted">{{ formatDate(row.created_at) }}</div></template></el-table-column>
        <el-table-column label="用户" min-width="140"><template #default="{ row }">{{ row.username }} <span class="muted">#{{ row.user_id }}</span></template></el-table-column>
        <el-table-column prop="model" label="平台模型" min-width="160" />
        <el-table-column label="应扣金额 / 元" prop="cost" min-width="165" align="right" sortable="custom"><template #default="{ row }"><span class="money">{{ formatMoney(row.cost) }}</span></template></el-table-column>
        <el-table-column label="结算时余额 / 元" min-width="165" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.balance_at_settlement) }}</span></template></el-table-column>
        <el-table-column label="状态" width="130"><template #default="{ row }"><StatusTag :value="row.settlement" /></template></el-table-column>
        <el-table-column label="操作" width="190" fixed="right"><template #default="{ row }"><el-button type="primary" link @click="show(row)">详情</el-button><template v-if="row.settlement === 'failed'"><el-button type="warning" link :disabled="busy" @click="open(row, 'collect')">追缴</el-button><el-button type="danger" link :disabled="busy" @click="open(row, 'waive')">豁免</el-button></template></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :page-sizes="[20, 50, 100]" :total="total" layout="total, sizes, prev, pager, next" @current-change="load" @size-change="search" /></div>
    </section>
    <el-drawer v-model="drawer" title="结算详情" size="min(720px, 92vw)"><template v-if="detail"><el-descriptions :column="1" border><el-descriptions-item label="请求编号">{{ detail.request_id }}</el-descriptions-item><el-descriptions-item label="时间">{{ formatDate(detail.created_at) }}</el-descriptions-item><el-descriptions-item label="用户">{{ detail.username }} #{{ detail.user_id }}</el-descriptions-item><el-descriptions-item label="平台模型">{{ detail.model }}</el-descriptions-item><el-descriptions-item label="应扣金额 / 元">{{ formatMoney(detail.cost) }}</el-descriptions-item><el-descriptions-item label="结算时余额 / 元">{{ formatMoney(detail.balance_at_settlement) }}</el-descriptions-item><el-descriptions-item label="结算状态"><StatusTag :value="detail.settlement" /></el-descriptions-item></el-descriptions><el-alert v-if="detail.error_msg" :title="detail.error_msg" type="error" :closable="false" show-icon style="margin-top: 20px" /><RouterLink :to="{ path: '/admin/requests', query: { request_id: detail.request_id } }"><el-button style="margin-top: 22px">查看请求与计费明细</el-button></RouterLink><div v-if="detail.settlement === 'failed'" class="page-actions" style="margin-top: 22px"><el-button type="warning" :disabled="busy" @click="open(detail, 'collect')">处理追缴</el-button><el-button type="danger" plain :disabled="busy" @click="open(detail, 'waive')">豁免欠费</el-button></div></template></el-drawer>
    <el-dialog v-model="dialog" :title="kind === 'collect' ? '确认处理追缴' : '豁免欠费'" width="560px" :close-on-click-modal="false" :close-on-press-escape="!busy" :show-close="!busy"><template v-if="target"><p>{{ target.username }} · {{ target.request_id }}</p><p class="settlement-amount">应扣 ¥ {{ formatMoney(target.cost) }}</p><el-alert v-if="kind === 'collect'" title="系统按当前可用余额扣款，余额不足时会保留差额。处理后本条记录不再支持重复追缴，请核对后提交。" type="warning" :closable="false" show-icon /><template v-else><el-alert title="豁免后本条记录不再追缴，请填写真实处理原因。" type="warning" :closable="false" show-icon /><el-form label-position="top" style="margin-top: 20px"><el-form-item label="豁免原因" required><el-input v-model="reason" type="textarea" :rows="3" :disabled="busy" placeholder="请输入豁免原因" maxlength="500" show-word-limit /></el-form-item></el-form></template></template><template #footer><el-button :disabled="busy" @click="dialog = false">取消</el-button><el-button :type="kind === 'collect' ? 'warning' : 'danger'" :loading="busy" :disabled="kind === 'waive' && !reason.trim()" @click="submit">{{ kind === 'collect' ? '确认处理追缴' : '确认豁免' }}</el-button></template></el-dialog>
    <el-dialog v-model="resultDialog" title="本次追缴结果" width="560px"><template v-if="result"><el-alert :title="result.shortfall > 0 ? '追缴处理已完成，仍有未追回差额' : '本次应扣金额已追回'" :type="result.shortfall > 0 ? 'warning' : 'success'" :closable="false" show-icon /><el-descriptions :column="1" border style="margin-top: 22px"><el-descriptions-item label="实际追回 / 元"><span class="money">{{ formatMoney(result.collected) }}</span></el-descriptions-item><el-descriptions-item label="未追回差额 / 元"><span class="money" :class="result.shortfall > 0 ? 'danger-text' : ''">{{ formatMoney(result.shortfall) }}</span></el-descriptions-item></el-descriptions><p class="muted">本条结算已处理，请结合资金流水核对本次结果。</p></template><template #footer><el-button type="primary" @click="resultDialog = false">我已知晓</el-button></template></el-dialog>
  </div>
</template>
<style scoped>.settlement-amount { font-size: 24px; font-variant-numeric: tabular-nums; color: var(--warning); }</style>
