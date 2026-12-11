<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { Refresh, Search } from '@element-plus/icons-vue'
import { operationsApi, type AdminOrder } from '@/api/operations'
import { useServerSort } from '@/composables/serverSort'
import { errorMessage, formatDate, formatMoney } from '@/utils/format'
import ColumnSettings from '@/components/ColumnSettings.vue'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'

const rows = ref<AdminOrder[]>([]), total = ref(0), page = ref(1), size = ref(20)
const filters = reactive({ q: '', status: 'pending' })
const hiddenColumns = ref<string[]>([])
const orderColumns = [
  { key: 'username', label: '用户' },
  { key: 'amount', label: '充值金额' },
  { key: 'status', label: '状态' },
  { key: 'proof', label: '凭证' },
  { key: 'remark', label: '备注' },
]
const { onSortChange, sortParams } = useServerSort(() => { page.value = 1; void load() })
const loading = ref(false), error = ref(''), drawer = ref(false), detail = ref<AdminOrder>()
const actionDialog = ref(false), actionKind = ref<'confirm' | 'reject'>('confirm'), actionOrder = ref<AdminOrder>()
const busy = ref(false), verified = ref(false), reason = ref('')
const proofUrl = ref(''), proofLoading = ref(false), proofError = ref('')
let generation = 0, proofGeneration = 0
async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const result = await operationsApi.orders({ ...filters, ...sortParams(), page: page.value, page_size: size.value })
    if (current !== generation) return
    rows.value = result.items; total.value = result.total
    const fresh = rows.value.find(row => row.id === detail.value?.id)
    if (fresh) detail.value = fresh
  } catch (cause) { if (current === generation) error.value = errorMessage(cause) }
  finally { if (current === generation) loading.value = false }
}
function search() { page.value = 1; void load() }
function releaseProof() {
  proofGeneration++
  if (proofUrl.value) URL.revokeObjectURL(proofUrl.value)
  proofUrl.value = ''; proofLoading.value = false; proofError.value = ''
}
function show(row: AdminOrder) { releaseProof(); detail.value = row; drawer.value = true }
async function loadProof() {
  if (!detail.value?.proof_image_url || proofLoading.value) return
  releaseProof()
  const current = proofGeneration, id = detail.value.id
  proofLoading.value = true
  try {
    const blob = await operationsApi.orderProof(id)
    if (current === proofGeneration && drawer.value && detail.value?.id === id) proofUrl.value = URL.createObjectURL(blob)
  } catch (cause) { if (current === proofGeneration) proofError.value = errorMessage(cause) }
  finally { if (current === proofGeneration) proofLoading.value = false }
}
function openAction(row: AdminOrder, kind: 'confirm' | 'reject') {
  if (busy.value || row.status !== 'pending') return
  actionOrder.value = row; actionKind.value = kind; reason.value = ''; verified.value = false; actionDialog.value = true
}
async function submitAction() {
  const order = actionOrder.value
  if (busy.value || !order || order.status !== 'pending') return
  if (actionKind.value === 'confirm' && !verified.value) { ElMessage.warning('请先核对实际到账'); return }
  if (actionKind.value === 'reject' && !reason.value.trim()) { ElMessage.warning('请填写拒绝原因'); return }
  busy.value = true
  try {
    const result = actionKind.value === 'confirm' ? await operationsApi.confirmOrder(order.id) : await operationsApi.rejectOrder(order.id, reason.value.trim())
    if (detail.value?.id === result.id) detail.value = result
    actionDialog.value = false
    ElMessage.success(actionKind.value === 'confirm' ? '订单已入账，余额和流水已更新' : '订单已拒绝')
    await load()
  } catch (cause) {
    ElMessage.error(`${errorMessage(cause)}；请核对最新订单状态后再操作`)
    actionDialog.value = false
    await load()
    try {
      const latest = await operationsApi.orders({ status: 'all', q: order.order_no, page: 1, page_size: 20 })
      const fresh = latest.items.find(row => row.id === order.id)
      if (fresh && detail.value?.id === fresh.id) detail.value = fresh
    } catch { /* The list retains its own retry control if reconciliation fails. */ }
  } finally { busy.value = false }
}
watch(drawer, open => { if (!open) releaseProof() })
onMounted(load)
onBeforeUnmount(() => { generation++; releaseProof() })
</script>
<template>
  <div class="page-stack">
    <PageHeader title="充值审核" description="核对转账凭证和实际到账，再确认充值入账"><el-button :icon="Refresh" :loading="loading" :disabled="busy" @click="load">刷新</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel">
      <el-form inline class="toolbar" @submit.prevent="search"><el-form-item><el-input v-model="filters.q" placeholder="订单号 / 用户名" clearable aria-label="订单关键词" /></el-form-item><el-form-item><el-select v-model="filters.status" aria-label="订单状态" @change="search"><el-option label="待审核" value="pending" /><el-option label="已入账" value="confirmed" /><el-option label="已拒绝" value="rejected" /><el-option label="已关闭" value="closed" /><el-option label="全部订单" value="all" /></el-select></el-form-item><el-button type="primary" :icon="Search" native-type="submit" :loading="loading">查询</el-button><ColumnSettings v-model="hiddenColumns" storage-key="admin-orders" :columns="orderColumns" /></el-form>
      <el-table :data="rows" v-loading="loading" row-key="id" stripe empty-text="没有符合条件的充值订单" @sort-change="onSortChange">
        <el-table-column label="订单 / 提交时间" prop="created_at" min-width="235" sortable="custom"><template #default="{ row }"><el-button link type="primary" @click="show(row)">{{ row.order_no }}</el-button><div class="muted">{{ formatDate(row.created_at) }}</div></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('username')" label="用户" min-width="140"><template #default="{ row }">{{ row.username }} <span class="muted">#{{ row.user_id }}</span></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('amount')" label="充值金额 / 元" prop="amount" min-width="160" align="right" sortable="custom"><template #default="{ row }"><span class="money">{{ formatMoney(row.amount) }}</span></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('status')" label="状态" width="110"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('proof')" label="凭证" width="100"><template #default="{ row }"><el-button v-if="row.proof_image_url" link type="primary" @click="show(row); loadProof()">查看凭证</el-button><span v-else class="muted">未上传</span></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('remark')" label="备注" min-width="150" show-overflow-tooltip><template #default="{ row }">{{ row.contact_remark || row.reject_reason || '—' }}</template></el-table-column>
        <el-table-column label="操作" width="190" fixed="right"><template #default="{ row }"><el-button link type="primary" @click="show(row)">详情</el-button><template v-if="row.status === 'pending'"><el-button link type="success" :disabled="busy" @click="openAction(row, 'confirm')">确认入账</el-button><el-button link type="danger" :disabled="busy" @click="openAction(row, 'reject')">拒绝</el-button></template></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :total="total" :page-sizes="[20, 50, 100]" layout="total, sizes, prev, pager, next" @current-change="load" @size-change="search" /></div>
    </section>
    <el-drawer v-model="drawer" title="充值订单详情" size="min(720px, 92vw)">
      <template v-if="detail">
        <el-descriptions :column="2" border><el-descriptions-item label="订单号" :span="2">{{ detail.order_no }}</el-descriptions-item><el-descriptions-item label="用户">{{ detail.username }} #{{ detail.user_id }}</el-descriptions-item><el-descriptions-item label="状态"><StatusTag :value="detail.status" /></el-descriptions-item><el-descriptions-item label="金额 / 元">{{ formatMoney(detail.amount) }}</el-descriptions-item><el-descriptions-item label="支付方式">{{ detail.payment_method === 'manual' ? '手动转账' : detail.payment_method }}</el-descriptions-item><el-descriptions-item label="提交时间" :span="2">{{ formatDate(detail.created_at) }}</el-descriptions-item><el-descriptions-item label="联系备注" :span="2">{{ detail.contact_remark || '—' }}</el-descriptions-item><el-descriptions-item label="拒绝原因" :span="2">{{ detail.reject_reason || '—' }}</el-descriptions-item><el-descriptions-item label="处理人">{{ detail.confirmed_by_name || '—' }}</el-descriptions-item><el-descriptions-item label="处理时间">{{ formatDate(detail.confirmed_at) }}</el-descriptions-item></el-descriptions>
        <section class="proof-section"><div class="panel-heading"><h3>转账凭证</h3><el-button v-if="detail.proof_image_url" size="small" :loading="proofLoading" @click="loadProof">{{ proofUrl ? '重新加载' : '加载凭证' }}</el-button></div><ErrorState v-if="proofError" :message="proofError" @retry="loadProof" /><el-image v-if="proofUrl" :src="proofUrl" :preview-src-list="[proofUrl]" preview-teleported fit="contain" class="proof-image"><template #error><span class="muted">图片加载失败，请重新加载</span></template></el-image><el-empty v-else-if="!proofLoading && !proofError" :description="detail.proof_image_url ? '点击加载凭证，核对后可放大查看' : '用户未上传转账凭证'" :image-size="70" /></section>
        <div v-if="detail.status === 'pending'" class="page-actions"><el-button type="success" :disabled="busy" @click="openAction(detail, 'confirm')">确认入账</el-button><el-button type="danger" plain :disabled="busy" @click="openAction(detail, 'reject')">拒绝订单</el-button></div>
      </template>
    </el-drawer>
    <el-dialog v-model="actionDialog" :title="actionKind === 'confirm' ? '确认充值入账' : '拒绝充值订单'" width="560px" :close-on-click-modal="false" :close-on-press-escape="!busy" :show-close="!busy">
      <template v-if="actionOrder"><p>订单 {{ actionOrder.order_no }} · {{ actionOrder.username }}</p><p class="action-amount">¥ {{ formatMoney(actionOrder.amount) }}</p><template v-if="actionKind === 'confirm'"><el-alert title="确认后将为用户增加余额并生成充值流水，请以实际到账为准。" type="warning" :closable="false" show-icon /><el-checkbox v-model="verified" :disabled="busy" style="margin-top: 20px">我已核对实际到账与订单金额一致</el-checkbox></template><el-form v-else label-position="top" style="margin-top: 20px"><el-form-item label="拒绝原因" required><el-input v-model="reason" type="textarea" :rows="3" :disabled="busy" maxlength="500" show-word-limit placeholder="请说明凭证或款项存在的问题" /></el-form-item></el-form></template>
      <template #footer><el-button :disabled="busy" @click="actionDialog = false">取消</el-button><el-button :type="actionKind === 'confirm' ? 'success' : 'danger'" :loading="busy" :disabled="actionKind === 'confirm' ? !verified : !reason.trim()" @click="submitAction">{{ actionKind === 'confirm' ? '确认入账' : '确认拒绝' }}</el-button></template>
    </el-dialog>
  </div>
</template>
<style scoped>.proof-section { margin-block: 28px; }.proof-image { display: block; width: 100%; max-height: 430px; border-radius: 8px; border: 1px solid var(--line); }.action-amount { font-size: 26px; font-weight: 650; color: var(--accent-soft); font-variant-numeric: tabular-nums; }</style>
