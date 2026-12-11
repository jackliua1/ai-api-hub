<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox, type FormInstance, type FormRules } from 'element-plus'
import { Plus, Refresh } from '@element-plus/icons-vue'
import { systemApi, type Announcement } from '@/api/system'
import { dialogGuard } from '@/composables/dirtyConfirm'
import { errorMessage, formatDate } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'

const rows = ref<Announcement[]>([]), loading = ref(false), saving = ref(false), error = ref('')
const query = ref(''), status = ref(''), page = ref(1), size = ref(20)
const dialog = ref(false), editId = ref<number>(), form = ref<FormInstance>(), detail = ref<Announcement>(), drawer = ref(false)
const values = reactive({ title: '', content: '', level: 'normal', status: 'on' })
const formSnapshot = ref('')
const formDirty = () => JSON.stringify(values) !== formSnapshot.value
const guardDialog = dialogGuard(formDirty)
const rules: FormRules = { title: [{ required: true, whitespace: true, message: '请输入标题', trigger: 'blur' }], content: [{ required: true, whitespace: true, message: '请输入公告正文', trigger: 'blur' }] }
const filtered = computed(() => rows.value.filter(row => (!status.value || row.status === status.value) && `${row.title} ${row.content}`.toLowerCase().includes(query.value.toLowerCase())))
const visible = computed(() => filtered.value.slice((page.value - 1) * size.value, page.value * size.value))
async function load() {
  loading.value = true; error.value = ''
  try { rows.value = (await systemApi.announcements()).items; page.value = Math.min(page.value, Math.max(1, Math.ceil(filtered.value.length / size.value))) }
  catch (cause) { error.value = errorMessage(cause) }
  finally { loading.value = false }
}
function edit(row?: Announcement) {
  editId.value = row?.id
  Object.assign(values, row ? { title: row.title, content: row.content, level: row.level, status: row.status } : { title: '', content: '', level: 'normal', status: 'on' })
  form.value?.clearValidate()
  formSnapshot.value = JSON.stringify(values)
  dialog.value = true
}
async function save() {
  if (saving.value || !await form.value?.validate().catch(() => false)) return
  saving.value = true
  try {
    const body = { ...values, title: values.title.trim(), content: values.content.trim() }
    if (editId.value) await systemApi.updateAnnouncement(editId.value, body)
    else await systemApi.createAnnouncement(body)
    ElMessage.success(editId.value ? '公告已更新' : '公告已发布'); dialog.value = false; await load()
  } catch (cause) { ElMessage.error(errorMessage(cause)) }
  finally { saving.value = false }
}
async function toggle(row: Announcement) {
  if (saving.value) return
  try { await ElMessageBox.confirm(`${row.status === 'on' ? '下线' : '发布'}公告“${row.title}”？`, '变更公告状态', { type: 'warning', confirmButtonText: '确认', cancelButtonText: '取消' }) }
  catch { return }
  saving.value = true
  try { await systemApi.updateAnnouncement(row.id, { title: row.title, content: row.content, level: row.level, status: row.status === 'on' ? 'off' : 'on' }); ElMessage.success('状态已更新'); await load() }
  catch (cause) { ElMessage.error(errorMessage(cause)); await load() }
  finally { saving.value = false }
}
async function remove(row: Announcement) {
  if (saving.value) return
  try { await ElMessageBox.confirm(`删除公告“${row.title}”？删除后无法恢复。`, '删除公告', { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' }) }
  catch { return }
  saving.value = true
  try { await systemApi.deleteAnnouncement(row.id); ElMessage.success('公告已删除'); await load() }
  catch (cause) { ElMessage.error(errorMessage(cause)) }
  finally { saving.value = false }
}
onMounted(load)
</script>
<template>
  <div class="page-stack">
    <PageHeader title="公告管理" description="维护面向用户的平台通知与运营公告"><el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button><el-button type="primary" :icon="Plus" @click="edit()">发布公告</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel">
      <div class="toolbar"><el-input v-model="query" clearable placeholder="搜索标题或正文" @input="page = 1" /><el-select v-model="status" aria-label="发布状态" @change="page = 1"><el-option label="全部状态" value="" /><el-option label="已发布" value="on" /><el-option label="已下线" value="off" /></el-select></div>
      <el-table :data="visible" v-loading="loading" row-key="id" stripe empty-text="暂无公告，点击右上角发布第一条公告">
        <el-table-column label="公告标题" min-width="260" show-overflow-tooltip><template #default="{ row }"><el-button link type="primary" @click="detail = row; drawer = true">{{ row.title }}</el-button></template></el-table-column>
        <el-table-column label="级别" width="100"><template #default="{ row }"><StatusTag :value="row.level" /></template></el-table-column>
        <el-table-column label="状态" width="100"><template #default="{ row }"><el-tag :type="row.status === 'on' ? 'success' : 'info'">{{ row.status === 'on' ? '已发布' : '已下线' }}</el-tag></template></el-table-column>
        <el-table-column label="发布时间" min-width="180"><template #default="{ row }">{{ formatDate(row.published_at) }}</template></el-table-column>
        <el-table-column label="操作" width="200" fixed="right"><template #default="{ row }"><el-button link type="primary" :disabled="saving" @click="edit(row)">编辑</el-button><el-button link type="warning" :disabled="saving" @click="toggle(row)">{{ row.status === 'on' ? '下线' : '发布' }}</el-button><el-button link type="danger" :disabled="saving" @click="remove(row)">删除</el-button></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :page-sizes="[20, 50, 100]" :total="filtered.length" layout="total, sizes, prev, pager, next" @size-change="page = 1" /></div>
    </section>
    <el-dialog v-model="dialog" :title="editId ? '编辑公告' : '发布公告'" width="680px" :close-on-click-modal="false" :close-on-press-escape="!saving" :show-close="!saving" :before-close="guardDialog">
      <el-alert v-if="!editId" title="创建后立即发布，请核对公告内容。" type="info" :closable="false" show-icon style="margin-bottom: 20px" />
      <el-form ref="form" :model="values" :rules="rules" label-position="top" :disabled="saving" @submit.prevent="save">
        <div class="form-section-title">基本信息</div>
        <el-form-item label="标题" prop="title"><el-input v-model="values.title" maxlength="200" show-word-limit /></el-form-item>
        <div class="detail-grid"><el-form-item label="级别"><el-select v-model="values.level"><el-option label="普通" value="normal" /><el-option label="通知" value="notice" /><el-option label="重要" value="important" /></el-select></el-form-item><el-form-item v-if="editId" label="状态"><el-select v-model="values.status"><el-option label="已发布" value="on" /><el-option label="已下线" value="off" /></el-select></el-form-item></div>
        <div class="form-section-title">公告内容</div>
        <el-form-item label="正文（Markdown 文本）" prop="content"><el-input v-model="values.content" type="textarea" :rows="12" placeholder="请输入公告正文，支持保存 Markdown 文本" /></el-form-item>
      </el-form>
      <template #footer><el-button :disabled="saving" @click="dialog = false">取消</el-button><el-button type="primary" :loading="saving" @click="save">{{ editId ? '保存修改' : '确认发布' }}</el-button></template>
    </el-dialog>
    <el-drawer v-model="drawer" title="公告详情" size="min(560px, 92vw)"><template v-if="detail"><h2>{{ detail.title }}</h2><p class="muted">{{ formatDate(detail.published_at) }}</p><pre class="announcement-content">{{ detail.content }}</pre></template></el-drawer>
  </div>
</template>
<style scoped>.announcement-content { white-space: pre-wrap; overflow-wrap: anywhere; font: inherit; font-size: 14px; line-height: 1.9; padding-top: 20px; border-top: 1px solid var(--line); }</style>
