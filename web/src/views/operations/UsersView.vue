<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { CopyDocument, Key, Plus, Refresh, User } from '@element-plus/icons-vue'
import { emptyPage, operationsApi, type AdminUser, type ApiKey, type IssuedKey, type UserTransaction } from '@/api/operations'
import { dialogGuard } from '@/composables/dirtyConfirm'
import { useServerSort } from '@/composables/serverSort'
import { errorMessage, formatDate, formatMoney, formatNumber } from '@/utils/format'
import ColumnSettings from '@/components/ColumnSettings.vue'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'

const users = ref(emptyPage<AdminUser>())
const page = ref(1), pageSize = ref(20), loading = ref(false), error = ref('')
const filters = reactive({ q: '', status: 'all', role: 'all' })
const busy = ref(false), formError = ref('')
const createOpen = ref(false), editOpen = ref(false), balanceOpen = ref(false), resetOpen = ref(false), keyOpen = ref(false), issuedOpen = ref(false)
const detailOpen = ref(false), detailLoading = ref(false), detailError = ref('')
const detailUser = ref<AdminUser>(), selectedId = ref<number>()
const transactions = ref(emptyPage<UserTransaction>()), keys = ref(emptyPage<ApiKey>())
const transactionPage = ref(1), keyPage = ref(1)
// 用户流水抽屉过滤：type 空 = 全部类型，range 7d/30d（与用户端流水页一致）。
const transactionFilters = reactive({ type: '' as '' | 'recharge' | 'consume' | 'adjust', range: '7d' as '7d' | '30d' })
const issuedKey = ref<IssuedKey | null>(null)

const userTable = ref<{ clearSelection: () => void }>()
const selection = ref<AdminUser[]>([])
const batchBusy = ref(false)
const hiddenColumns = ref<string[]>([])
const userColumns = [
  { key: 'role', label: '角色' },
  { key: 'status', label: '状态' },
  { key: 'balance', label: '余额' },
  { key: 'total_spent', label: '累计消费' },
  { key: 'key_count', label: 'Key' },
  { key: 'last_login_at', label: '最后登录' },
  { key: 'created_at', label: '注册时间' },
]
const { onSortChange, sortParams } = useServerSort(() => { page.value = 1; void load() })

const createForm = reactive<{ username: string; password: string; remark: string; balance: number | undefined }>({ username: '', password: '', remark: '', balance: 0 })
const editForm = reactive<{ status: string; remark: string }>({ status: 'active', remark: '' })
const balanceForm = reactive<{ delta: number | undefined; reason: string }>({ delta: undefined, reason: '' })
const resetForm = reactive({ password: '', confirmation: '' })
const keyForm = reactive<{
  name: string
  concurrency_limit: number | undefined
  rate_limit_rpm: number | undefined
  daily_spend_limit: number | undefined
  allowed_models: string
  ip_whitelist: string
  expires_at: string
}>({ name: '', concurrency_limit: undefined, rate_limit_rpm: undefined, daily_spend_limit: undefined, allowed_models: '', ip_whitelist: '', expires_at: '' })

const createSnapshot = ref(''), editSnapshot = ref(''), balanceSnapshot = ref(''), resetSnapshot = ref(''), keySnapshot = ref('')
const guardCreate = dialogGuard(() => JSON.stringify(createForm) !== createSnapshot.value)
const guardEdit = dialogGuard(() => JSON.stringify(editForm) !== editSnapshot.value)
const guardBalance = dialogGuard(() => JSON.stringify(balanceForm) !== balanceSnapshot.value)
const guardReset = dialogGuard(() => JSON.stringify(resetForm) !== resetSnapshot.value)
const guardKey = dialogGuard(() => JSON.stringify(keyForm) !== keySnapshot.value)

let listGeneration = 0
let detailGeneration = 0
let alive = true

function listParams() {
  return { ...sortParams(), q: filters.q.trim(), status: filters.status, role: filters.role, page: page.value, page_size: pageSize.value }
}

async function load() {
  const current = ++listGeneration
  loading.value = true; error.value = ''
  try {
    const data = await operationsApi.users(listParams())
    if (!alive || current !== listGeneration) return
    const last = Math.max(1, Math.ceil(data.total / pageSize.value))
    if (page.value > last) { page.value = last; await load(); return }
    users.value = data
  } catch (cause) {
    if (alive && current === listGeneration) error.value = errorMessage(cause)
  } finally {
    if (alive && current === listGeneration) loading.value = false
  }
}
function search() { page.value = 1; void load() }
function changePageSize() { page.value = 1; void load() }
function onSelectionChange(rows: AdminUser[]) { selection.value = rows }

// Batch status change loops the per-user endpoint: each request is an
// independent state update, and the summary reports partial failures.
async function batchSetStatus(status: 'active' | 'disabled') {
  if (batchBusy.value || busy.value) return
  if (selection.value.some(row => row.role === 'admin')) { ElMessage.error('不能批量操作管理员账号'); return }
  const targets = selection.value.filter(row => row.status !== status)
  if (!targets.length) { ElMessage.info('选中的用户均已处于该状态'); return }
  try {
    await ElMessageBox.confirm(`将${status === 'active' ? '启用' : '禁用'}选中的 ${targets.length} 个用户？`, '确认批量操作', { type: 'warning', confirmButtonText: status === 'active' ? '启用' : '禁用', cancelButtonText: '取消' })
  } catch { return }
  batchBusy.value = true
  let failed = 0
  for (const row of targets) {
    try { await operationsApi.updateUser(row.id, { status }) } catch { failed++ }
  }
  batchBusy.value = false
  userTable.value?.clearSelection()
  selection.value = []
  if (failed) ElMessage.warning(`已处理 ${targets.length - failed} 个用户，${failed} 个失败，请核对后重试`)
  else ElMessage.success(`已${status === 'active' ? '启用' : '禁用'} ${targets.length} 个用户`)
  await load()
}
function openCreate() {
  Object.assign(createForm, { username: '', password: '', remark: '', balance: 0 }); formError.value = ''
  createSnapshot.value = JSON.stringify(createForm)
  createOpen.value = true
}
function openEdit(row: AdminUser) {
  selectedId.value = row.id; Object.assign(editForm, { status: row.status, remark: row.remark || '' }); formError.value = ''
  editSnapshot.value = JSON.stringify(editForm)
  editOpen.value = true
}
function openBalance(row: AdminUser) {
  selectedId.value = row.id; Object.assign(balanceForm, { delta: undefined, reason: '' }); formError.value = ''
  balanceSnapshot.value = JSON.stringify(balanceForm)
  balanceOpen.value = true
}
function openReset(row: AdminUser) {
  selectedId.value = row.id; Object.assign(resetForm, { password: '', confirmation: '' }); formError.value = ''
  resetSnapshot.value = JSON.stringify(resetForm)
  resetOpen.value = true
}
function validFinite(value: number | undefined) { return value !== undefined && Number.isFinite(value) }
function selectedUser() {
  return users.value.items.find(row => row.id === selectedId.value) || (detailUser.value?.id === selectedId.value ? detailUser.value : undefined)
}
function clearPasswords() { createForm.password = ''; resetForm.password = ''; resetForm.confirmation = '' }

async function createUser() {
  if (busy.value) return
  if (!createForm.username.trim() || createForm.username.trim().length > 64) { formError.value = '用户名不能为空且不能超过 64 个字符'; return }
  if (!createForm.password) { formError.value = '请输入初始密码'; return }
  if (!validFinite(createForm.balance) || (createForm.balance || 0) < 0) { formError.value = '初始余额不能为负数'; return }
  const data = { username: createForm.username.trim(), password: createForm.password, remark: createForm.remark.trim() || undefined, balance: createForm.balance || 0 }
  busy.value = true; formError.value = ''
  try {
    try { await ElMessageBox.confirm(`创建用户 ${data.username}？`, '确认新增用户', { confirmButtonText: '创建', cancelButtonText: '取消' }) }
    catch { return }
    await operationsApi.createUser(data)
    if (!alive) return
    createOpen.value = false; ElMessage.success('用户已创建'); await load()
  } catch (cause) {
    if (alive) { createOpen.value = false; ElMessage.error(errorMessage(cause)); await load() }
  } finally { if (alive) busy.value = false }
}

async function saveEdit() {
  if (busy.value || !selectedId.value) return
  const id = selectedId.value, data = { status: editForm.status, remark: editForm.remark.trim() }
  busy.value = true; formError.value = ''
  try {
    try { await ElMessageBox.confirm('保存用户状态和备注？', '确认编辑', { confirmButtonText: '保存', cancelButtonText: '取消' }) }
    catch { return }
    await operationsApi.updateUser(id, data)
    if (!alive) return
    editOpen.value = false; ElMessage.success('用户资料已更新'); await refreshAfterReadOnlyChange(id)
  } catch (cause) {
    if (alive) { editOpen.value = false; ElMessage.error(errorMessage(cause)); await refreshAfterReadOnlyChange(id) }
  } finally { if (alive) busy.value = false }
}

async function adjustBalance() {
  if (busy.value || !selectedId.value) return
  const delta = balanceForm.delta
  if (typeof delta !== 'number' || !Number.isFinite(delta) || delta === 0) { formError.value = '余额变化必须是非零数字'; return }
  if (!balanceForm.reason.trim()) { formError.value = '余额变化必须填写原因'; return }
  const id = selectedId.value, reason = balanceForm.reason.trim()
  busy.value = true; formError.value = ''
  try {
    try { await ElMessageBox.confirm(`余额将${delta > 0 ? '增加' : '减少'} ${formatMoney(Math.abs(delta))}，原因：${reason}`, '确认余额调整', { type: delta < 0 ? 'warning' : 'info', confirmButtonText: '确认调整', cancelButtonText: '取消' }) }
    catch { return }
    await operationsApi.updateUser(id, { balance_delta: delta, reason })
    if (!alive) return
    balanceOpen.value = false; ElMessage.success('余额已调整'); await refreshAfterReadOnlyChange(id)
  } catch (cause) {
    if (!alive) return
    balanceOpen.value = false
    ElMessage.error(`${errorMessage(cause)}。已刷新用户状态和流水，请以实际余额为准，未自动重试。`)
    await refreshAfterReadOnlyChange(id)
  } finally { if (alive) busy.value = false }
}

async function kick(row: AdminUser) {
  if (busy.value) return
  try { await ElMessageBox.confirm(`踢出 ${row.username} 的全部登录会话？`, '确认踢出', { type: 'warning', confirmButtonText: '踢出', cancelButtonText: '取消' }) }
  catch { return }
  busy.value = true
  try {
    await operationsApi.kickUser(row.id)
    if (alive) { ElMessage.success('已踢出该用户的全部会话'); await refreshAfterReadOnlyChange(row.id) }
  } catch (cause) { if (alive) ElMessage.error(errorMessage(cause)) }
  finally { if (alive) busy.value = false }
}

async function resetPassword() {
  if (busy.value || !selectedId.value) return
  if (!resetForm.password || resetForm.password.length < 8) { formError.value = '新密码至少 8 个字符'; return }
  if (resetForm.password !== resetForm.confirmation) { formError.value = '两次输入的密码不一致'; return }
  const id = selectedId.value
  busy.value = true; formError.value = ''
  try {
    try { await ElMessageBox.confirm('重置后该用户的所有会话都会失效，是否继续？', '确认重置密码', { type: 'warning', confirmButtonText: '重置密码', cancelButtonText: '取消' }) }
    catch { return }
    await operationsApi.resetPassword(id, resetForm.password)
    if (alive) { resetOpen.value = false; ElMessage.success('密码已重置，用户需要重新登录'); await refreshAfterReadOnlyChange(id) }
  } catch (cause) { if (alive) { resetOpen.value = false; ElMessage.error(errorMessage(cause)) } }
  finally { if (alive) busy.value = false }
}

async function openDetail(row: AdminUser) {
  selectedId.value = row.id; detailOpen.value = true; detailUser.value = undefined; detailError.value = ''; transactionPage.value = 1; keyPage.value = 1
  await loadDetail(row.id)
}
async function loadDetail(id = selectedId.value) {
  if (!id) return
  const current = ++detailGeneration
  detailLoading.value = true; detailError.value = ''
  try {
    const [user, tx, keyPageData] = await Promise.all([
      operationsApi.user(id),
      operationsApi.userTransactions(id, {
        page: transactionPage.value,
        page_size: 10,
        ...(transactionFilters.type ? { type: transactionFilters.type } : {}),
        range: transactionFilters.range,
      }),
      operationsApi.userKeys(id, { page: keyPage.value, page_size: 10 }),
    ])
    if (!alive || current !== detailGeneration || selectedId.value !== id) return
    detailUser.value = user; transactions.value = tx; keys.value = keyPageData
  } catch (cause) {
    if (alive && current === detailGeneration) detailError.value = errorMessage(cause)
  } finally { if (alive && current === detailGeneration) detailLoading.value = false }
}
async function refreshAfterReadOnlyChange(id: number) {
  selectedId.value = id
  await Promise.all([load(), loadDetail(id)])
}
function detailRetry() { if (selectedId.value) void loadDetail(selectedId.value) }
function applyTransactionFilters() { transactionPage.value = 1; void loadDetail() }
function closeDetail() { detailOpen.value = false; ++detailGeneration }

function openIssueKey() {
  Object.assign(keyForm, { name: '', concurrency_limit: undefined, rate_limit_rpm: undefined, daily_spend_limit: undefined, allowed_models: '', ip_whitelist: '', expires_at: '' }); formError.value = ''
  keySnapshot.value = JSON.stringify(keyForm)
  keyOpen.value = true
}
async function issueKey() {
  if (busy.value || !selectedId.value) return
  const id = selectedId.value
  const models = keyForm.allowed_models.split(',').map(item => item.trim()).filter(Boolean)
  busy.value = true; formError.value = ''
  try {
    const issued = await operationsApi.issueUserKey(id, {
      name: keyForm.name.trim() || null,
      concurrency_limit: keyForm.concurrency_limit ?? null,
      rate_limit_rpm: keyForm.rate_limit_rpm ?? null,
      daily_spend_limit: keyForm.daily_spend_limit ?? null,
      allowed_models: models,
      ip_whitelist: keyForm.ip_whitelist.split(',').map(item => item.trim()).filter(Boolean),
      expires_at: keyForm.expires_at ? new Date(keyForm.expires_at).toISOString() : null,
    })
    if (!alive) return
    issuedKey.value = issued; keyOpen.value = false; issuedOpen.value = true; ElMessage.success('Key 已签发；完整 Key 仅显示这一次'); await loadDetail(id)
  } catch (cause) { if (alive) { keyOpen.value = false; ElMessage.error(errorMessage(cause)); await loadDetail(id) } }
  finally { if (alive) busy.value = false }
}
async function revokeKey(row: ApiKey) {
  if (busy.value || !selectedId.value || row.status === 'revoked') return
  try { await ElMessageBox.confirm(`吊销 ${row.key_prefix}？吊销后不可恢复。`, '确认吊销 Key', { type: 'warning', confirmButtonText: '吊销', cancelButtonText: '取消' }) }
  catch { return }
  busy.value = true
  try {
    await operationsApi.revokeUserKey(selectedId.value, row.id)
    if (alive) { ElMessage.success('Key 已吊销'); await loadDetail(selectedId.value) }
  } catch (cause) { if (alive) ElMessage.error(errorMessage(cause)) }
  finally { if (alive) busy.value = false }
}
async function copy(value: string) {
  try { await navigator.clipboard.writeText(value); if (alive) ElMessage.success('已复制') }
  catch { if (alive) ElMessage.warning('复制失败，请手动选择复制') }
}
function issuedClosed() { issuedKey.value = null }

onMounted(load)
onBeforeUnmount(() => { alive = false; ++listGeneration; ++detailGeneration; issuedKey.value = null })
</script>

<template>
  <div class="page-stack">
    <PageHeader title="用户管理" description="管理账户状态、余额、登录会话与 API Key">
      <el-button :icon="Refresh" :loading="loading" :disabled="busy" @click="load">刷新</el-button>
      <el-button type="primary" :icon="Plus" :disabled="busy" @click="openCreate">新增用户</el-button>
    </PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel">
      <div class="toolbar">
        <el-input v-model="filters.q" clearable placeholder="搜索用户名或用户 ID" aria-label="搜索用户名或用户 ID" @keyup.enter="search" @clear="search" />
        <el-select v-model="filters.status" aria-label="用户状态" @change="search"><el-option label="全部状态" value="all" /><el-option label="正常" value="active" /><el-option label="待审核" value="pending" /><el-option label="已禁用" value="disabled" /></el-select>
        <el-select v-model="filters.role" aria-label="用户角色" @change="search"><el-option label="全部角色" value="all" /><el-option label="普通用户" value="user" /><el-option label="管理员" value="admin" /></el-select>
        <el-button type="primary" :disabled="busy || batchBusy" @click="search">查询</el-button>
        <ColumnSettings v-model="hiddenColumns" storage-key="admin-users" :columns="userColumns" />
        <el-button v-if="selection.length" :disabled="busy || batchBusy" @click="batchSetStatus('active')">批量启用（{{ selection.length }}）</el-button>
        <el-button v-if="selection.length" type="warning" :disabled="busy || batchBusy" @click="batchSetStatus('disabled')">批量禁用（{{ selection.length }}）</el-button>
      </div>
      <el-table ref="userTable" v-loading="loading" :data="users.items" row-key="id" stripe empty-text="暂无用户" @selection-change="onSelectionChange" @sort-change="onSortChange">
        <el-table-column type="selection" width="42" :selectable="(row: AdminUser) => row.role !== 'admin'" />
        <el-table-column label="用户" min-width="190"><template #default="{ row }"><button class="user-link" type="button" @click="openDetail(row)"><span class="user-avatar"><User /></span><span><strong>{{ row.username }}</strong><small>ID {{ row.id }}</small></span></button></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('role')" label="角色" width="100"><template #default="{ row }"><StatusTag :value="row.role" /></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('status')" label="状态" width="110"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('balance')" prop="balance" label="余额" min-width="140" align="right" sortable="custom"><template #default="{ row }"><span class="money">{{ formatMoney(row.balance) }}</span></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('total_spent')" prop="total_spent" label="累计消费" min-width="140" align="right" sortable="custom"><template #default="{ row }"><span class="money muted">{{ formatMoney(row.total_spent) }}</span></template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('key_count')" label="Key" width="80" align="right"><template #default="{ row }">{{ formatNumber(row.key_count) }}</template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('last_login_at')" prop="last_login_at" label="最后登录" min-width="180" sortable="custom"><template #default="{ row }">{{ formatDate(row.last_login_at) }}</template></el-table-column>
        <el-table-column v-if="!hiddenColumns.includes('created_at')" prop="created_at" label="注册时间" min-width="180" sortable="custom"><template #default="{ row }">{{ formatDate(row.created_at) }}</template></el-table-column>
        <el-table-column label="操作" fixed="right" width="270"><template #default="{ row }"><el-button link type="primary" :disabled="busy || batchBusy" @click="openDetail(row)">详情</el-button><el-button link type="primary" :disabled="busy || batchBusy" @click="openBalance(row)">调余额</el-button><el-button link type="warning" :disabled="busy || batchBusy" @click="kick(row)">踢出</el-button></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="pageSize" :total="users.total" :page-sizes="[20, 50, 100]" layout="total, sizes, prev, pager, next" :disabled="busy || batchBusy" @current-change="load" @size-change="changePageSize" /></div>
    </section>

    <el-dialog v-model="createOpen" title="新增用户" width="560px" :show-close="!busy" :close-on-click-modal="false" :close-on-press-escape="!busy" :before-close="guardCreate">
      <el-alert v-if="formError" :title="formError" type="error" :closable="false" class="form-message" />
      <el-form :model="createForm" label-position="top" :disabled="busy" @submit.prevent="createUser">
        <el-form-item label="用户名" required><el-input v-model="createForm.username" maxlength="64" show-word-limit autocomplete="username" /></el-form-item>
        <el-form-item label="初始密码" required><el-input v-model="createForm.password" type="password" show-password autocomplete="new-password" /></el-form-item>
        <el-form-item label="初始余额"><el-input-number v-model="createForm.balance" :min="0" :precision="6" controls-position="right" class="full-number" /></el-form-item>
        <el-form-item label="备注"><el-input v-model="createForm.remark" type="textarea" :rows="3" maxlength="500" show-word-limit /></el-form-item>
      </el-form>
      <template #footer><el-button :disabled="busy" @click="createOpen = false">取消</el-button><el-button type="primary" :loading="busy" @click="createUser">创建用户</el-button></template>
    </el-dialog>

    <el-dialog v-model="editOpen" title="编辑用户" width="560px" :show-close="!busy" :close-on-click-modal="false" :close-on-press-escape="!busy" :before-close="guardEdit">
      <el-alert v-if="formError" :title="formError" type="error" :closable="false" class="form-message" />
      <el-form :model="editForm" label-position="top" :disabled="busy">
        <el-form-item label="状态"><el-select v-model="editForm.status" class="full-number"><el-option label="正常" value="active" /><el-option label="待审核" value="pending" /><el-option label="已禁用" value="disabled" /></el-select></el-form-item>
        <el-form-item label="备注"><el-input v-model="editForm.remark" type="textarea" :rows="4" maxlength="500" show-word-limit /></el-form-item>
      </el-form>
      <template #footer><el-button :disabled="busy" @click="editOpen = false">取消</el-button><el-button type="primary" :loading="busy" @click="saveEdit">保存</el-button></template>
    </el-dialog>

    <el-dialog v-model="balanceOpen" title="调整余额" width="560px" :show-close="!busy" :close-on-click-modal="false" :close-on-press-escape="!busy" :before-close="guardBalance">
      <p class="muted">当前用户：{{ selectedUser()?.username || `ID ${selectedId}` }}。负数表示扣减，余额不会低于 0。</p>
      <el-alert v-if="formError" :title="formError" type="error" :closable="false" class="form-message" />
      <el-form :model="balanceForm" label-position="top" :disabled="busy">
        <el-form-item label="余额变化" required><el-input-number v-model="balanceForm.delta" :precision="6" controls-position="right" class="full-number" placeholder="例如 10 或 -3.5" /></el-form-item>
        <el-form-item label="调整原因" required><el-input v-model="balanceForm.reason" type="textarea" :rows="4" maxlength="500" show-word-limit placeholder="该原因会写入余额流水" /></el-form-item>
      </el-form>
      <template #footer><el-button :disabled="busy" @click="balanceOpen = false">取消</el-button><el-button type="primary" :loading="busy" @click="adjustBalance">确认调整</el-button></template>
    </el-dialog>

    <el-dialog v-model="resetOpen" title="重置密码" width="460px" :show-close="!busy" :close-on-click-modal="false" :close-on-press-escape="!busy" :before-close="guardReset">
      <el-alert v-if="formError" :title="formError" type="error" :closable="false" class="form-message" />
      <el-form :model="resetForm" label-position="top" :disabled="busy">
        <el-form-item label="新密码" required><el-input v-model="resetForm.password" type="password" show-password autocomplete="new-password" /></el-form-item>
        <el-form-item label="确认新密码" required><el-input v-model="resetForm.confirmation" type="password" show-password autocomplete="new-password" /></el-form-item>
      </el-form>
      <template #footer><el-button :disabled="busy" @click="resetOpen = false">取消</el-button><el-button type="warning" :loading="busy" @click="resetPassword">重置密码</el-button></template>
    </el-dialog>

    <el-drawer v-model="detailOpen" title="用户详情" size="min(720px, 92vw)" :destroy-on-close="false" @closed="closeDetail">
      <ErrorState v-if="detailError" :message="detailError" @retry="detailRetry" />
      <div v-loading="detailLoading" class="detail-content">
        <template v-if="detailUser">
          <div class="detail-heading"><div class="detail-identity"><span class="large-avatar"><User /></span><div><h2>{{ detailUser.username }}</h2><p class="muted">用户 ID {{ detailUser.id }} · {{ detailUser.email || '未填写邮箱' }}</p></div></div><div class="detail-actions"><StatusTag :value="detailUser.status" /><el-button size="small" @click="openEdit(detailUser)">编辑</el-button><el-button size="small" type="warning" @click="openReset(detailUser)">重置密码</el-button></div></div>
          <el-descriptions :column="2" border class="detail-summary"><el-descriptions-item label="余额"><span class="money">{{ formatMoney(detailUser.balance) }}</span></el-descriptions-item><el-descriptions-item label="角色"><StatusTag :value="detailUser.role" /></el-descriptions-item><el-descriptions-item label="累计消费"><span class="money">{{ formatMoney(detailUser.total_spent) }}</span></el-descriptions-item><el-descriptions-item label="今日消费"><span class="money">{{ formatMoney(detailUser.today_spend) }}</span></el-descriptions-item><el-descriptions-item label="注册来源">{{ detailUser.signup_source || '—' }}</el-descriptions-item><el-descriptions-item label="注册时间">{{ formatDate(detailUser.created_at) }}</el-descriptions-item><el-descriptions-item label="备注" :span="2">{{ detailUser.remark || '—' }}</el-descriptions-item></el-descriptions>
          <section class="drawer-section"><div class="section-heading"><div><h3>余额流水</h3><p class="muted">按该用户查看充值、消费与人工调整记录</p></div><div class="tx-filters"><el-select v-model="transactionFilters.type" size="small" aria-label="流水类型" style="width: 108px" @change="applyTransactionFilters"><el-option label="全部类型" value="" /><el-option label="充值" value="recharge" /><el-option label="消费" value="consume" /><el-option label="调整" value="adjust" /></el-select><el-select v-model="transactionFilters.range" size="small" aria-label="流水时间范围" style="width: 108px" @change="applyTransactionFilters"><el-option label="近 7 天" value="7d" /><el-option label="近 30 天" value="30d" /></el-select><el-button size="small" @click="loadDetail(detailUser.id)">刷新</el-button></div></div><el-table v-loading="detailLoading" :data="transactions.items" size="small" empty-text="暂无流水"><el-table-column label="时间" min-width="165"><template #default="{ row }">{{ formatDate(row.created_at) }}</template></el-table-column><el-table-column label="类型" width="90"><template #default="{ row }"><StatusTag :value="row.type" /></template></el-table-column><el-table-column label="金额" width="125" align="right"><template #default="{ row }"><span class="money" :class="row.amount < 0 ? 'danger-text' : 'success-text'">{{ row.amount > 0 ? '+' : '' }}{{ formatMoney(row.amount) }}</span></template></el-table-column><el-table-column label="余额" width="125" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.balance_after) }}</span></template></el-table-column><el-table-column label="备注" min-width="180" show-overflow-tooltip><template #default="{ row }">{{ row.remark || '—' }}</template></el-table-column></el-table><div class="drawer-pagination"><el-pagination v-model:current-page="transactionPage" small :page-size="transactions.page_size || 10" :total="transactions.total" layout="prev, pager, next" :disabled="detailLoading" @current-change="() => loadDetail(detailUser?.id)" /></div></section>
          <section class="drawer-section"><div class="section-heading"><div><h3>API Key</h3><p class="muted">完整 Key 仅在签发成功时展示一次，列表不会保存或再次显示明文</p></div><el-button type="primary" size="small" :icon="Key" @click="openIssueKey">代签 Key</el-button></div><el-table v-loading="detailLoading" :data="keys.items" size="small" empty-text="暂无 API Key"><el-table-column label="名称 / 前缀" min-width="190"><template #default="{ row }"><strong>{{ row.name || '未命名' }}</strong><small class="key-prefix">{{ row.key_prefix }}</small></template></el-table-column><el-table-column label="状态" width="100"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column><el-table-column label="限制" min-width="170"><template #default="{ row }"><span class="muted">RPM {{ row.rate_limit_rpm ?? '默认' }} · 并发 {{ row.concurrency_limit ?? '默认' }}</span></template></el-table-column><el-table-column label="最后使用" min-width="165"><template #default="{ row }">{{ formatDate(row.last_used_at) }}</template></el-table-column><el-table-column label="操作" width="90"><template #default="{ row }"><el-button link type="danger" :disabled="busy || row.status === 'revoked'" @click="revokeKey(row)">吊销</el-button></template></el-table-column></el-table><div class="drawer-pagination"><el-pagination v-model:current-page="keyPage" small :page-size="keys.page_size || 10" :total="keys.total" layout="prev, pager, next" :disabled="detailLoading" @current-change="() => loadDetail(detailUser?.id)" /></div></section>
        </template>
      </div>
    </el-drawer>

    <el-dialog v-model="keyOpen" title="代签 API Key" width="560px" :show-close="!busy" :close-on-click-modal="false" :close-on-press-escape="!busy" :before-close="guardKey">
      <el-alert v-if="formError" :title="formError" type="error" :closable="false" class="form-message" />
      <el-form :model="keyForm" label-position="top" :disabled="busy">
        <div class="form-section-title">基本信息</div>
        <el-form-item label="名称"><el-input v-model="keyForm.name" maxlength="64" placeholder="便于识别的名称，可选" /></el-form-item>
        <div class="form-section-title">额度与限制</div>
        <div class="detail-grid"><el-form-item label="并发限制"><el-input-number v-model="keyForm.concurrency_limit" :min="1" :precision="0" controls-position="right" class="full-number" placeholder="留空使用默认值" /></el-form-item><el-form-item label="每分钟请求数"><el-input-number v-model="keyForm.rate_limit_rpm" :min="1" :precision="0" controls-position="right" class="full-number" placeholder="留空使用默认值" /></el-form-item></div>
        <el-form-item label="每日消费上限"><el-input-number v-model="keyForm.daily_spend_limit" :min="0" :precision="6" controls-position="right" class="full-number" placeholder="留空不限制" /></el-form-item>
        <div class="form-section-title">访问范围</div>
        <el-form-item label="允许的模型"><el-input v-model="keyForm.allowed_models" placeholder="多个模型用逗号分隔，留空全部允许" /></el-form-item>
        <el-form-item label="IP 白名单"><el-input v-model="keyForm.ip_whitelist" placeholder="多个 IP/CIDR 用逗号分隔，留空不限制" /></el-form-item>
        <el-form-item label="过期时间"><el-date-picker v-model="keyForm.expires_at" type="datetime" value-format="YYYY-MM-DDTHH:mm:ssZ" placeholder="留空不过期" class="full-number" /></el-form-item>
      </el-form>
      <template #footer><el-button :disabled="busy" @click="keyOpen = false">取消</el-button><el-button type="primary" :loading="busy" @click="issueKey">签发 Key</el-button></template>
    </el-dialog>
    <el-dialog v-model="issuedOpen" title="Key 已签发" width="560px" :close-on-click-modal="false" @closed="issuedClosed"><el-alert title="请立即复制完整 Key。关闭此窗口后将无法再次查看明文，只能吊销后重新签发。" type="warning" :closable="false" /><p class="muted issued-label">{{ issuedKey?.name || '未命名 Key' }} · {{ issuedKey?.key_prefix }}</p><el-input :model-value="issuedKey?.key || ''" readonly aria-label="新签发的完整 API Key"><template #append><el-button :icon="CopyDocument" @click="copy(issuedKey?.key || '')">复制</el-button></template></el-input><template #footer><el-button type="primary" @click="issuedOpen = false">我已安全保存</el-button></template></el-dialog>
  </div>
</template>

<style scoped>
.toolbar { margin-bottom: 20px; }
.user-link { display: inline-flex; align-items: center; gap: 10px; color: inherit; border: 0; background: transparent; cursor: pointer; text-align: left; padding: 0; }
.user-link:hover strong { color: var(--accent-soft); }
.user-link strong, .user-link small, .key-prefix { display: block; }
.user-link small, .key-prefix { color: var(--muted); font-size: 11px; margin-top: 3px; }
.user-avatar, .large-avatar { display: inline-flex; align-items: center; justify-content: center; border-radius: 9px; color: var(--accent-soft); background: var(--accent-surface); flex-shrink: 0; }
.user-avatar { width: 30px; height: 30px; }
.large-avatar { width: 42px; height: 42px; border-radius: 12px; }
.form-message { margin-bottom: 20px; }
.full-number { width: 100%; }
.detail-content { min-height: 260px; }
.detail-heading, .section-heading, .detail-identity, .detail-actions { display: flex; align-items: center; }
.detail-heading, .section-heading { justify-content: space-between; gap: 16px; }
.detail-heading { margin-bottom: 22px; }
.detail-identity { gap: 12px; }
.detail-identity h2 { margin: 0 0 4px; }
.detail-identity p { margin: 0; }
.detail-actions { gap: 8px; }
.detail-summary { margin-bottom: 28px; }
.drawer-section { border-top: 1px solid var(--line); padding-top: 22px; margin-top: 26px; }
.section-heading { margin-bottom: 16px; }
.tx-filters { display: flex; align-items: center; gap: 8px; }
.section-heading h3 { margin-bottom: 4px; }
.section-heading p { margin: 0; }
.drawer-pagination { display: flex; justify-content: flex-end; margin-top: 12px; }
.issued-label { margin: 18px 0 8px; }
@media(max-width: 900px) { .detail-heading { align-items: flex-start; flex-direction: column; } }
</style>
