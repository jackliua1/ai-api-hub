<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Plus, Refresh, CopyDocument, Download } from '@element-plus/icons-vue'
import { emptyPage, operationsApi, type AdminInvite } from '@/api/operations'
import { confirmDiscard } from '@/composables/dirtyConfirm'
import { useServerSort } from '@/composables/serverSort'
import { downloadBlob, errorMessage, formatDate, formatNumber } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'

const result = ref(emptyPage<AdminInvite>())
const page = ref(1), pageSize = ref(20), loading = ref(false), error = ref(''), busy = ref(false)
const { onSortChange, sortParams } = useServerSort(() => { page.value = 1; void load() })
const createOpen = ref(false), editOpen = ref(false), codesOpen = ref(false), codes = ref<string[]>([])
const target = ref<AdminInvite>()
const createForm = reactive<{ count: number | undefined; max_uses: number | undefined }>({ count: 1, max_uses: 1 })
const editForm = reactive<{ max_uses: number | undefined; status: string }>({ max_uses: 1, status: 'active' })
const createSnapshot = ref(''), editSnapshot = ref('')
const createDirty = () => JSON.stringify(createForm) !== createSnapshot.value
const editDirty = () => JSON.stringify(editForm) !== editSnapshot.value
async function guardCreate(done: () => void) { if (await confirmDiscard(createDirty)) done() }
async function guardEdit(done: () => void) { if (await confirmDiscard(editDirty)) done() }
const formError = ref('')
let generation = 0, alive = true

async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const data = await operationsApi.invites({ ...sortParams(), page: page.value, page_size: pageSize.value })
    if (!alive || current !== generation) return
    const last = Math.max(1, Math.ceil(data.total / pageSize.value))
    if (page.value > last) { page.value = last; await load(); return }
    result.value = data
  } catch (cause) { if (alive && current === generation) error.value = errorMessage(cause) }
  finally { if (alive && current === generation) loading.value = false }
}
function resize() { page.value = 1; void load() }
function openCreate() {
  Object.assign(createForm, { count: 1, max_uses: 1 }); formError.value = ''
  createSnapshot.value = JSON.stringify(createForm)
  createOpen.value = true
}
function openEdit(row: AdminInvite) {
  target.value = row; Object.assign(editForm, { max_uses: row.max_uses, status: row.status })
  formError.value = ''
  editSnapshot.value = JSON.stringify(editForm)
  editOpen.value = true
}
function positiveInteger(value: number | undefined): value is number {
  return value !== undefined && Number.isSafeInteger(value) && value > 0
}
async function create() {
  if (busy.value) return
  if (!positiveInteger(createForm.count) || createForm.count > 500 || !positiveInteger(createForm.max_uses)) {
    formError.value = '生成数量须为 1–500 的整数，每码可用次数须为正整数'; return
  }
  const data = { count: createForm.count, max_uses: createForm.max_uses }
  busy.value = true; formError.value = ''
  try {
    try { await ElMessageBox.confirm(`生成 ${data.count} 个邀请码，每个可使用 ${data.max_uses} 次？`, '确认生成', { type: 'warning', confirmButtonText: '生成', cancelButtonText: '取消' }) }
    catch { return }
    const response = await operationsApi.createInvites(data)
    if (!alive) return
    codes.value = response.codes; createOpen.value = false; codesOpen.value = true
    ElMessage.success(`已生成 ${response.codes.length} 个邀请码`)
    page.value = 1; await load()
  } catch (cause) {
    if (!alive) return
    createOpen.value = false
    ElMessage.error(`${errorMessage(cause)}。请先查看列表确认生成结果。`)
    await load()
  } finally { if (alive) busy.value = false }
}
async function save() {
  if (busy.value || !target.value) return
  if (!positiveInteger(editForm.max_uses) || editForm.max_uses < target.value.used_count) {
    formError.value = '可用次数须为正整数，且不能低于已使用次数'; return
  }
  const row = target.value, data = { max_uses: editForm.max_uses, status: editForm.status }
  busy.value = true; formError.value = ''
  try {
    try { await ElMessageBox.confirm(`保存邀请码 ${row.code} 的次数和状态？`, '确认修改', { confirmButtonText: '保存', cancelButtonText: '取消' }) }
    catch { return }
    await operationsApi.updateInvite(row.id, data)
    if (!alive) return
    editOpen.value = false; ElMessage.success('邀请码已更新'); await load()
  } catch (cause) {
    if (!alive) return
    editOpen.value = false; ElMessage.error(errorMessage(cause)); await load()
  } finally { if (alive) busy.value = false }
}
async function remove(row: AdminInvite) {
  if (busy.value || row.used_count > 0) return
  busy.value = true
  try {
    try { await ElMessageBox.confirm(`删除未使用的邀请码 ${row.code}？删除后无法恢复。`, '删除邀请码', { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' }) }
    catch { return }
    await operationsApi.deleteInvite(row.id)
    if (!alive) return
    ElMessage.success('邀请码已删除'); await load()
  } catch (cause) { if (alive) { ElMessage.error(errorMessage(cause)); await load() } }
  finally { if (alive) busy.value = false }
}
async function copy(value: string) {
  try { await navigator.clipboard.writeText(value); if (alive) ElMessage.success('已复制') }
  catch { if (alive) ElMessage.warning('复制失败，请选择文本后手动复制') }
}
function exportCodes() {
  downloadBlob(new Blob([codes.value.join('\n')], { type: 'text/plain;charset=utf-8' }), `invites-${new Date().toISOString().slice(0, 10)}.txt`)
}
onMounted(load)
onBeforeUnmount(() => { alive = false; ++generation; codes.value = [] })
</script>

<template>
  <div class="page-stack">
    <PageHeader title="邀请码" description="管理注册入口、使用次数与邀请码状态">
      <el-button :icon="Refresh" :loading="loading" :disabled="busy" @click="load">刷新</el-button>
      <el-button type="primary" :icon="Plus" :disabled="busy" @click="openCreate">批量生成</el-button>
    </PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel">
      <div class="panel-heading"><h2>邀请码列表</h2><span class="muted">已使用的邀请码保留记录，可通过编辑停用</span></div>
      <el-table v-loading="loading" :data="result.items" row-key="id" stripe empty-text="暂无邀请码，点击批量生成创建注册入口" @sort-change="onSortChange">
        <el-table-column label="邀请码" min-width="240"><template #default="{ row }"><span class="money">{{ row.code }}</span><el-button text circle :icon="CopyDocument" :aria-label="`复制邀请码 ${row.code}`" @click="copy(row.code)" /></template></el-table-column>
        <el-table-column label="已用次数" prop="used_count" min-width="110" align="right" sortable="custom"><template #default="{ row }"><span class="money">{{ formatNumber(row.used_count) }}</span></template></el-table-column>
        <el-table-column label="可用次数" prop="max_uses" min-width="110" align="right" sortable="custom"><template #default="{ row }"><span class="money">{{ formatNumber(row.max_uses) }}</span></template></el-table-column>
        <el-table-column label="状态" width="130"><template #default="{ row }"><StatusTag :value="row.status" /><span v-if="row.used_count >= row.max_uses" class="muted exhausted">已用尽</span></template></el-table-column>
        <el-table-column label="创建人" min-width="130"><template #default="{ row }">{{ row.created_by_name || '—' }}</template></el-table-column>
        <el-table-column label="创建时间" prop="created_at" min-width="185" sortable="custom"><template #default="{ row }">{{ formatDate(row.created_at) }}</template></el-table-column>
        <el-table-column label="操作" fixed="right" width="160"><template #default="{ row }"><el-button link type="primary" :disabled="busy || loading || !!error" @click="openEdit(row)">编辑</el-button><el-button link type="danger" :disabled="busy || loading || !!error || row.used_count > 0" :title="row.used_count > 0 ? '已使用的邀请码不可删除，请改为停用' : '删除邀请码'" @click="remove(row)">删除</el-button></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="pageSize" :total="result.total" :page-sizes="[20, 50, 100]" layout="total, sizes, prev, pager, next" :disabled="busy" @current-change="load" @size-change="resize" /></div>
    </section>
    <el-dialog v-model="createOpen" title="批量生成邀请码" width="460px" :show-close="!busy" :close-on-click-modal="false" :close-on-press-escape="!busy" :before-close="guardCreate">
      <el-alert v-if="formError" :title="formError" type="error" :closable="false" class="form-message" />
      <el-form :model="createForm" label-position="top" :disabled="busy" @submit.prevent="create">
        <el-form-item label="生成数量（1–500）" required><el-input-number v-model="createForm.count" :min="1" :max="500" :precision="0" controls-position="right" aria-label="生成数量" /></el-form-item>
        <el-form-item label="每码可用次数" required><el-input-number v-model="createForm.max_uses" :min="1" :max="2147483647" :precision="0" controls-position="right" aria-label="每码可用次数" /></el-form-item>
      </el-form>
      <template #footer><el-button :disabled="busy" @click="createOpen = false">取消</el-button><el-button type="primary" :loading="busy" @click="create">生成邀请码</el-button></template>
    </el-dialog>
    <el-dialog v-model="editOpen" title="编辑邀请码" width="460px" :show-close="!busy" :close-on-click-modal="false" :close-on-press-escape="!busy" :before-close="guardEdit">
      <p class="muted money">{{ target?.code }}</p>
      <el-alert v-if="formError" :title="formError" type="error" :closable="false" class="form-message" />
      <el-form :model="editForm" label-position="top" :disabled="busy" @submit.prevent="save">
        <el-form-item label="可用次数" required><el-input-number v-model="editForm.max_uses" :min="Math.max(1, target?.used_count || 0)" :max="2147483647" :precision="0" controls-position="right" aria-label="可用次数" /></el-form-item>
        <el-form-item label="状态" required><el-select v-model="editForm.status" aria-label="邀请码状态"><el-option label="启用" value="active" /><el-option label="停用" value="disabled" /></el-select></el-form-item>
        <p class="muted">已使用 {{ formatNumber(target?.used_count) }} 次；停用后不能继续注册。</p>
      </el-form>
      <template #footer><el-button :disabled="busy" @click="editOpen = false">取消</el-button><el-button type="primary" :loading="busy" @click="save">保存修改</el-button></template>
    </el-dialog>
    <el-dialog v-model="codesOpen" title="邀请码已生成" width="560px" :close-on-click-modal="false" @closed="codes = []">
      <p class="muted">本批生成 {{ codes.length }} 个邀请码，可复制或导出后交付。</p>
      <el-input :model-value="codes.join('\n')" type="textarea" :rows="10" readonly aria-label="本批邀请码" />
      <template #footer><el-button :icon="CopyDocument" @click="copy(codes.join('\n'))">复制全部</el-button><el-button :icon="Download" @click="exportCodes">导出文本</el-button><el-button type="primary" @click="codesOpen = false">完成</el-button></template>
    </el-dialog>
  </div>
</template>

<style scoped>
.form-message { margin-bottom: 20px; }
.exhausted { display: block; font-size: 11px; }
.el-input-number { width: 100%; }
</style>
