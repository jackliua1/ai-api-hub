<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { Refresh } from '@element-plus/icons-vue'
import { userApi } from '@/api/user'
import type { UserOrder } from '@/api/types'
import { useAuthStore } from '@/stores/auth'
import { errorMessage, formatDate, formatMoney } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'

const auth = useAuthStore()
const rows = ref<UserOrder[]>([]), total = ref(0), page = ref(1), size = ref(20)
const loading = ref(false), error = ref(''), profileError = ref(''), profileLoading = ref(false)
const busy = ref(false), formError = ref(''), actionError = ref(''), uncertain = ref(false)
const values = reactive({ amount: '', contact_remark: '' })
const proofFile = ref<File | null>(null), proofPreview = ref(''), proofError = ref(''), proofInput = ref<HTMLInputElement>()
const cancelTarget = ref<UserOrder | null>(null)
let active = true, generation = 0, profileGeneration = 0
const maxProofSize = 5 * 1024 * 1024
const proofTypes = new Set(['image/jpeg', 'image/png', 'image/webp'])

async function load() {
  const current = ++generation
  loading.value = true
  error.value = ''
  try {
    const result = await userApi.orders({ page: page.value, page_size: size.value })
    if (!active || current !== generation) return
    rows.value = result.items
    total.value = result.total
  } catch (cause) {
    if (active && current === generation) error.value = errorMessage(cause)
  } finally {
    if (active && current === generation) loading.value = false
  }
}

async function refreshProfile() {
  const current = ++profileGeneration
  profileLoading.value = true
  profileError.value = ''
  try {
    await auth.refreshProfile()
  } catch (cause) {
    if (active && current === profileGeneration) profileError.value = errorMessage(cause)
  } finally {
    if (active && current === profileGeneration) profileLoading.value = false
  }
}

async function refreshState() { await Promise.all([load(), refreshProfile()]) }

function releasePreview() {
  if (proofPreview.value) URL.revokeObjectURL(proofPreview.value)
  proofPreview.value = ''
}

function clearProof() {
  releasePreview()
  proofFile.value = null
  proofError.value = ''
  if (proofInput.value) proofInput.value.value = ''
}

function onProofChange(event: Event) {
  if (busy.value) return
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  clearProof()
  if (!file) return
  if (!/\.(jpe?g|png|webp)$/i.test(file.name) || !proofTypes.has(file.type)) {
    proofError.value = '仅支持 JPG、JPEG、PNG 或 WebP 图片，请重新选择'
    return
  }
  if (file.size === 0 || file.size > maxProofSize) {
    proofError.value = '图片须大于 0 字节且不超过 5 MiB'
    return
  }
  proofFile.value = file
  proofPreview.value = URL.createObjectURL(file)
}

async function createOrder() {
  if (busy.value || uncertain.value) return
  formError.value = ''
  const rawAmount = values.amount.trim()
  const amount = Number(rawAmount)
  if (!/^\d+(?:\.\d{1,6})?$/.test(rawAmount) || !Number.isFinite(amount) || amount <= 0) {
    formError.value = '请填写大于 0 的实际转账金额，最多 6 位小数'
    return
  }
  if (proofError.value) { formError.value = '请重新选择有效凭证，或清除凭证后提交'; return }
  const data = new FormData()
  data.append('amount', rawAmount)
  data.append('payment_method', 'manual')
  data.append('contact_remark', values.contact_remark.trim())
  if (proofFile.value) data.append('proof', proofFile.value, proofFile.value.name)
  busy.value = true
  actionError.value = ''
  try {
    const created = await userApi.createOrder(data)
    if (!active) return
    values.amount = ''
    values.contact_remark = ''
    clearProof()
    page.value = 1
    ElMessage.success(`订单 ${created.order_no} 已提交，待运营审核；当前不会自动增加余额`)
    await refreshState()
  } catch (cause) {
    if (!active) return
    uncertain.value = true
    actionError.value = `${errorMessage(cause)}；本次提交结果尚需核对，请先检查最新订单和余额，避免重复创建订单。`
    page.value = 1
    await refreshState()
  } finally {
    if (active) busy.value = false
  }
}

function openCancel(order: UserOrder) {
  if (busy.value || uncertain.value || order.status !== 'pending') return
  cancelTarget.value = order
}

async function cancelOrder() {
  const order = cancelTarget.value
  if (busy.value || uncertain.value || !order || order.status !== 'pending') return
  busy.value = true
  actionError.value = ''
  try {
    await userApi.cancelOrder(order.id)
    if (!active) return
    ElMessage.success('订单已取消；取消订单不代表退款，如已转账请联系运营核对')
    cancelTarget.value = null
    await refreshState()
  } catch (cause) {
    if (!active) return
    cancelTarget.value = null
    uncertain.value = true
    actionError.value = `${errorMessage(cause)}；本次取消结果尚需核对，请检查最新订单状态与余额后再操作。`
    await refreshState()
  } finally {
    if (active) busy.value = false
  }
}

function acknowledgeState() {
  if (busy.value || loading.value || profileLoading.value || error.value || profileError.value) return
  uncertain.value = false
  actionError.value = ''
}

function changeSize() { page.value = 1; void load() }
onMounted(refreshState)
onBeforeUnmount(() => { active = false; generation++; profileGeneration++; clearProof() })
</script>

<template>
  <div class="page-stack user-orders-page">
    <PageHeader title="充值" description="手动转账 · 提交后待运营审核，确认实际到账后才会增加余额">
      <span class="muted">当前余额 <strong class="money">¥ {{ formatMoney(auth.user?.balance) }}</strong></span>
      <el-button :icon="Refresh" :loading="loading || profileLoading" :disabled="busy" @click="refreshState">刷新状态</el-button>
    </PageHeader>
    <el-alert title="请先联系运营确认收款信息，再进行转账" description="当前页面未提供收款账号或二维码。请使用你已有的运营联系渠道核对收款信息、金额与备注，再按实际转账情况提交订单。" type="warning" :closable="false" show-icon />
    <div v-if="actionError" class="order-action-error" role="alert">
      <p>{{ actionError }}</p>
      <p class="muted">系统仅回读订单与账户资料，不会自动重发资金操作。确认前，请不要重复提交或取消。</p>
      <el-button v-if="uncertain" :disabled="busy || loading || profileLoading || !!error || !!profileError" @click="acknowledgeState">已核对最新订单和余额，继续操作</el-button>
    </div>
    <ErrorState v-if="profileError" :message="`余额刷新失败：${profileError}`" @retry="refreshProfile" />
    <div class="orders-grid">
      <section class="panel recharge-panel" aria-labelledby="create-order-title">
        <h2 id="create-order-title">创建充值订单</h2>
        <p class="muted">支付方式：手动转账。提交订单不会自动入账。</p>
        <form class="recharge-form" novalidate @submit.prevent="createOrder">
          <div v-if="formError" role="alert" class="order-form-error">{{ formError }}</div>
          <div class="recharge-field">
            <label for="recharge-amount">充值金额（元）</label>
            <el-input id="recharge-amount" v-model="values.amount" type="number" min="0.000001" step="0.000001" inputmode="decimal" :disabled="busy || uncertain" placeholder="按实际转账金额填写" required aria-describedby="recharge-amount-hint" />
            <small id="recharge-amount-hint" class="muted">须与实际转账金额一致，最多 6 位小数</small>
          </div>
          <div class="recharge-field">
            <label for="recharge-proof">转账凭证（可选）</label>
            <div class="proof-upload">
              <input id="recharge-proof" ref="proofInput" type="file" accept=".jpg,.jpeg,.png,.webp,image/jpeg,image/png,image/webp" :disabled="busy || uncertain" aria-describedby="proof-hint" @change="onProofChange">
              <p id="proof-hint" class="muted">JPG / JPEG / PNG / WebP，最大 5 MiB。上传结果以服务端最终校验为准。</p>
              <img v-if="proofPreview" :src="proofPreview" alt="本次选择的转账凭证预览" class="proof-preview">
              <p v-if="proofFile" class="proof-file-name">{{ proofFile.name }}</p>
              <p v-if="proofError" role="alert" class="order-form-error">{{ proofError }}</p>
              <el-button v-if="proofFile || proofError" size="small" :disabled="busy || uncertain" @click="clearProof">清除凭证</el-button>
            </div>
          </div>
          <div class="recharge-field">
            <label for="recharge-remark">联系备注</label>
            <el-input id="recharge-remark" v-model="values.contact_remark" :disabled="busy || uncertain" type="textarea" :rows="3" placeholder="如转账尾号、摘要或与运营约定的核对信息" />
          </div>
          <el-button type="primary" native-type="submit" :loading="busy && !cancelTarget" :disabled="busy || uncertain" class="recharge-submit">提交订单</el-button>
        </form>
      </section>
      <section class="panel order-list-panel" aria-labelledby="order-list-title" :aria-busy="loading">
        <div class="panel-heading"><h2 id="order-list-title">充值记录</h2><span class="muted">以最新订单状态为准</span></div>
        <ErrorState v-if="error" :message="error" @retry="load" />
        <el-table :data="rows" v-loading="loading" row-key="id" empty-text="暂无充值订单">
          <el-table-column label="订单号 / 时间" min-width="200"><template #default="{ row }"><span class="order-number">{{ row.order_no }}</span><div class="muted">{{ formatDate(row.created_at) }}</div></template></el-table-column>
          <el-table-column label="金额 / 元" min-width="155" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.amount) }}</span></template></el-table-column>
          <el-table-column label="状态" width="105"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
          <el-table-column label="备注 / 拒绝原因" min-width="180"><template #default="{ row }"><div v-if="row.status === 'rejected'" class="danger-text">拒绝原因：{{ row.reject_reason || '未提供，请联系运营核对' }}</div><div class="order-remark">{{ row.contact_remark || '—' }}</div><div v-if="row.proof_image_url" class="muted">已提交凭证</div><div v-if="row.confirmed_at" class="muted">处理于 {{ formatDate(row.confirmed_at) }}</div></template></el-table-column>
          <el-table-column label="操作" width="100" fixed="right"><template #default="{ row }"><el-button v-if="row.status === 'pending'" link type="danger" :disabled="busy || loading || uncertain" @click="openCancel(row)">取消订单</el-button><span v-else class="muted">—</span></template></el-table-column>
        </el-table>
        <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :disabled="loading || busy" :total="total" :page-sizes="[20, 50, 100]" layout="total, sizes, prev, pager, next" @current-change="load" @size-change="changeSize" /></div>
      </section>
    </div>
    <el-dialog :model-value="!!cancelTarget" title="确认取消充值订单" width="490px" :close-on-click-modal="false" :close-on-press-escape="!busy" :show-close="!busy" @update:model-value="(open: boolean) => { if (!open && !busy) cancelTarget = null }">
      <p>订单 {{ cancelTarget?.order_no }} · ¥ {{ formatMoney(cancelTarget?.amount) }}</p>
      <p>仅待审核订单可以取消。取消后不会自动退款；如果已经转账，请联系运营核对款项。</p>
      <template #footer><el-button :disabled="busy" @click="cancelTarget = null">保留订单</el-button><el-button type="danger" :loading="busy" :disabled="busy" @click="cancelOrder">确认取消订单</el-button></template>
    </el-dialog>
  </div>
</template>

<style scoped>
.orders-grid { display: grid; grid-template-columns: minmax(290px, .8fr) minmax(0, 1.8fr); gap: 24px; align-items: start; }
.recharge-panel > .muted { line-height: 1.8; margin-block: 12px 22px; }
.recharge-form { display: grid; gap: 22px; }
.recharge-field { display: grid; gap: 9px; min-width: 0; }
.recharge-field > label { font-size: 13px; color: var(--text-regular); }
.proof-upload { border: 1px dashed var(--accent-border); background: var(--surface-soft); padding: 18px; border-radius: 8px; }
.proof-upload input { max-width: 100%; font-size: 12px; color: var(--text-regular); }
.proof-upload p { line-height: 1.7; margin-block: 12px; }
.proof-upload input:focus-visible { outline: 2px solid var(--accent); outline-offset: 4px; }
.proof-preview { width: 100%; max-height: 260px; object-fit: contain; display: block; border: 1px solid var(--line); border-radius: 6px; background: var(--surface); }
.proof-file-name { overflow-wrap: anywhere; font-size: 12px; }
.recharge-submit { width: 100%; }
.order-form-error { margin: 0; color: var(--danger); font-size: 13px; line-height: 1.7; }
.order-action-error { padding: 14px 18px; border: 1px solid var(--danger-border); background: var(--danger-surface); color: var(--danger); border-radius: 8px; }
.order-action-error p { margin-block: 0 12px; font-size: 13px; line-height: 1.8; }
.order-number { font: 12px Consolas, monospace; overflow-wrap: anywhere; }
.order-remark { font-size: 12px; overflow-wrap: anywhere; }
.order-list-panel :deep(.error-state) { margin-bottom: 18px; }
@media (max-width: 1120px) { .orders-grid { grid-template-columns: 1fr; } }
@media (max-width: 680px) { .user-orders-page :deep(.page-header) { flex-direction: column; align-items: flex-start; gap: 16px; } .user-orders-page :deep(.page-actions) { flex-wrap: wrap; } .table-footer { overflow-x: auto; justify-content: flex-start; } }
</style>
