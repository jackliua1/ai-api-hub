<script setup lang="ts">
import { onBeforeUnmount, onDeactivated, onMounted, ref } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { ElMessage } from 'element-plus'
import { Plus, Refresh } from '@element-plus/icons-vue'
import { userApi } from '@/api/user'
import type { ApiKey, IssueKeyInput, UpdateKeyInput } from '@/api/types'
import { errorMessage, formatDate, formatMoney } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'
import ApiKeyForm from '@/components/user/ApiKeyForm.vue'
import OneTimeKeyDialog from '@/components/user/OneTimeKeyDialog.vue'

const rows = ref<ApiKey[]>([]), total = ref(0), page = ref(1), size = ref(20)
const loading = ref(false), error = ref(''), busy = ref(false), actionError = ref('')
const formOpen = ref(false), editingKey = ref<ApiKey | null>(null)
const revokeTarget = ref<ApiKey | null>(null), oneTimeKey = ref('')
let active = true, generation = 0, secretGeneration = 0

async function load() {
  const current = ++generation
  loading.value = true
  error.value = ''
  try {
    const result = await userApi.keys({ page: page.value, page_size: size.value })
    if (!active || current !== generation) return
    rows.value = result.items
    total.value = result.total
  } catch (cause) {
    if (active && current === generation) error.value = errorMessage(cause)
  } finally {
    if (active && current === generation) loading.value = false
  }
}

function clearIssuedKey() {
  secretGeneration++
  oneTimeKey.value = ''
}

function openCreate() {
  if (busy.value || oneTimeKey.value) return
  editingKey.value = null
  actionError.value = ''
  formOpen.value = true
}

function openEdit(key: ApiKey) {
  if (busy.value || key.status === 'revoked') return
  editingKey.value = key
  actionError.value = ''
  formOpen.value = true
}

function closeForm() {
  if (busy.value) return
  formOpen.value = false
  editingKey.value = null
}

// PUT replaces every mutable field. Never reduce a status change to { status }.
function replacement(key: ApiKey, status: 'enabled' | 'disabled'): UpdateKeyInput {
  return {
    name: key.name ?? null,
    status,
    rate_limit_rpm: key.rate_limit_rpm ?? null,
    concurrency_limit: key.concurrency_limit ?? null,
    daily_spend_limit: key.daily_spend_limit ?? null,
    allowed_models: [...(key.allowed_models ?? [])],
    ip_whitelist: [...(key.ip_whitelist ?? [])],
    expires_at: key.expires_at ?? null,
  }
}

async function saveKey(input: IssueKeyInput | UpdateKeyInput) {
  if (busy.value || editingKey.value?.status === 'revoked') return
  const editing = editingKey.value
  const currentSecret = secretGeneration
  busy.value = true
  actionError.value = ''
  try {
    if (editing) {
      const status = ('status' in input ? input.status : editing.status) === 'disabled' ? 'disabled' : 'enabled'
      await userApi.updateKey(editing.id, { ...replacement(editing, status), ...input, status })
    } else {
      const issued = await userApi.issueKey(input)
      if (!active || currentSecret !== secretGeneration) return
      // Keep only the one-time string here; never put the issuance response in list state.
      oneTimeKey.value = issued.key
    }
    if (!active) return
    formOpen.value = false
    editingKey.value = null
    ElMessage.success(editing ? '密钥配置已更新' : '密钥已签发，请立即保存')
    if (!editing) page.value = 1
    await load()
  } catch (cause) {
    if (!active) return
    actionError.value = `${errorMessage(cause)}；请刷新密钥列表核对结果后再操作`
    await load()
  } finally {
    if (active) busy.value = false
  }
}

async function toggleKey(key: ApiKey) {
  if (busy.value || !['enabled', 'disabled'].includes(key.status)) return
  busy.value = true
  actionError.value = ''
  try {
    await userApi.updateKey(key.id, replacement(key, key.status === 'enabled' ? 'disabled' : 'enabled'))
    if (active) ElMessage.success(key.status === 'enabled' ? '密钥已停用' : '密钥已启用')
  } catch (cause) {
    if (active) actionError.value = `${errorMessage(cause)}；请核对最新密钥状态后再操作`
  } finally {
    if (active) {
      await load()
      busy.value = false
    }
  }
}

function openRevoke(key: ApiKey) {
  if (!busy.value && key.status !== 'revoked') {
    actionError.value = ''
    revokeTarget.value = key
  }
}

async function revokeKey() {
  const key = revokeTarget.value
  if (busy.value || !key || key.status === 'revoked') return
  busy.value = true
  actionError.value = ''
  try {
    await userApi.revokeKey(key.id)
    if (active) ElMessage.success('密钥已吊销，历史记录保留')
  } catch (cause) {
    if (active) actionError.value = `${errorMessage(cause)}；请核对最新密钥状态后再操作`
  } finally {
    if (active) {
      revokeTarget.value = null
      await load()
      busy.value = false
    }
  }
}

function changeSize() { page.value = 1; void load() }
onMounted(load)
onBeforeRouteLeave(clearIssuedKey)
onDeactivated(clearIssuedKey)
onBeforeUnmount(() => { active = false; generation++; clearIssuedKey() })
</script>

<template>
  <div class="page-stack user-keys-page">
    <PageHeader title="API 密钥" description="完整密钥仅签发时展示一次，可单独设置限额、模型与来源 IP 白名单">
      <el-button :icon="Refresh" :loading="loading" :disabled="busy" @click="load">刷新</el-button>
      <el-button type="primary" :icon="Plus" :disabled="busy || !!oneTimeKey" @click="openCreate">签发新密钥</el-button>
    </PageHeader>
    <div v-if="actionError" role="alert" class="key-action-error">{{ actionError }}</div>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel" aria-label="API 密钥列表" :aria-busy="loading">
      <p class="muted key-list-note">列表仅展示密钥前缀，无法再次查看或复制完整密钥。已吊销的密钥保留用于历史用量归属。</p>
      <el-table :data="rows" v-loading="loading" row-key="id" empty-text="还没有 API 密钥，点击“签发新密钥”开始使用">
        <el-table-column label="名称 / 创建时间" min-width="180">
          <template #default="{ row }"><strong>{{ row.name || '未命名密钥' }}</strong><div class="muted">{{ formatDate(row.created_at) }}</div></template>
        </el-table-column>
        <el-table-column label="密钥前缀" min-width="145"><template #default="{ row }"><span class="key-prefix">{{ row.key_prefix }}…</span></template></el-table-column>
        <el-table-column label="状态" width="105"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
        <el-table-column label="限额" min-width="215">
          <template #default="{ row }">
            <div class="key-limit">速率 {{ row.rate_limit_rpm == null ? '全局默认' : `${row.rate_limit_rpm} 次 / 分钟` }}</div>
            <div class="key-limit">并发 {{ row.concurrency_limit ?? '全局默认' }}</div>
            <div class="key-limit">日限额 {{ row.daily_spend_limit == null ? '不限' : `¥ ${formatMoney(row.daily_spend_limit)}` }}</div>
          </template>
        </el-table-column>
        <el-table-column label="模型 / IP 白名单" min-width="205">
          <template #default="{ row }"><div class="key-allowlist">{{ row.allowed_models?.length ? row.allowed_models.join('、') : '全部在售模型' }}</div><div class="muted key-allowlist">{{ row.ip_whitelist?.length ? row.ip_whitelist.join('、') : '不限来源 IP' }}</div></template>
        </el-table-column>
        <el-table-column label="过期时间" min-width="170"><template #default="{ row }">{{ row.expires_at ? formatDate(row.expires_at) : '长期有效' }}</template></el-table-column>
        <el-table-column label="最近使用" min-width="170"><template #default="{ row }">{{ row.last_used_at ? formatDate(row.last_used_at) : '从未使用' }}</template></el-table-column>
        <el-table-column label="操作" min-width="190" fixed="right">
          <template #default="{ row }">
            <span v-if="row.status === 'revoked'" class="muted">已吊销，不可恢复</span>
            <template v-else>
              <el-button link type="primary" :disabled="busy || loading" @click="openEdit(row)">编辑</el-button>
              <el-button link :disabled="busy || loading" @click="toggleKey(row)">{{ row.status === 'enabled' ? '停用' : '启用' }}</el-button>
              <el-button link type="danger" :disabled="busy || loading" @click="openRevoke(row)">吊销</el-button>
            </template>
          </template>
        </el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :disabled="loading || busy" :total="total" :page-sizes="[20, 50, 100]" layout="total, sizes, prev, pager, next" @current-change="load" @size-change="changeSize" /></div>
    </section>
    <el-alert title="建议每个应用或使用者单独签发密钥，便于分别设置权限、限额和追踪用量。" type="info" :closable="false" show-icon />
    <el-dialog v-model="formOpen" :title="editingKey ? '编辑 API 密钥' : '签发新密钥'" width="660px" :close-on-click-modal="false" :close-on-press-escape="!busy" :show-close="!busy" destroy-on-close>
      <ApiKeyForm v-if="formOpen" :initial="editingKey" :busy="busy" @submit="saveKey" @cancel="closeForm" />
    </el-dialog>
    <el-dialog :model-value="!!revokeTarget" title="确认吊销密钥" width="480px" :close-on-click-modal="false" :close-on-press-escape="!busy" :show-close="!busy" @update:model-value="(open: boolean) => { if (!open && !busy) revokeTarget = null }">
      <p>确认吊销 {{ revokeTarget?.name || revokeTarget?.key_prefix }}？吊销后立即失效且不可恢复，历史用量仍会保留。</p>
      <template #footer><el-button :disabled="busy" @click="revokeTarget = null">保留密钥</el-button><el-button type="danger" :loading="busy" :disabled="busy" @click="revokeKey">确认吊销</el-button></template>
    </el-dialog>
    <OneTimeKeyDialog v-if="oneTimeKey" :secret="oneTimeKey" @close="clearIssuedKey" />
  </div>
</template>

<style scoped>
.key-list-note { margin: 0 0 20px; line-height: 1.7; }
.key-prefix { font: 13px Consolas, monospace; white-space: nowrap; }
.key-limit { font-size: 12px; line-height: 1.8; font-variant-numeric: tabular-nums; }
.key-allowlist { overflow-wrap: anywhere; font-size: 12px; line-height: 1.8; }
.key-action-error { border: 1px solid var(--danger-border); border-radius: 8px; background: var(--danger-surface); color: var(--danger); padding: 14px 18px; font-size: 13px; line-height: 1.7; }
@media (max-width: 680px) { .user-keys-page :deep(.page-header) { align-items: flex-start; flex-direction: column; gap: 16px; } .table-footer { overflow-x: auto; justify-content: flex-start; } }
</style>
