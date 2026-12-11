<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'
import { formatDate, formatMoney, formatNumber, errorMessage } from '@/utils/format'
import type { Provider, ProviderInput, ProviderStatus } from '@/api/supply'
import { protocolLabel, protocolOptions, supplyApi } from '@/api/supply'
import { confirmDiscard } from '@/composables/dirtyConfirm'
import { confirmSupplyAction, isHttpUrl, useSupplyList } from './useSupplyList'

interface ProviderForm {
  code: string
  name: string
  adapter: string
  protocol: string
  website: string
  status: ProviderStatus
  remark: string
}

const newForm = (): ProviderForm => ({
  code: '',
  name: '',
  adapter: 'openaicompat',
  protocol: 'chat_completions',
  website: '',
  status: 'active',
  remark: '',
})

const list = useSupplyList(supplyApi.providers)
const query = ref('')
const statusFilter = ref<ProviderStatus | ''>('')
const dialogVisible = ref(false)
const formRef = ref<FormInstance>()
const editingId = ref<number | null>(null)
const submitting = ref(false)
const actionId = ref<number | null>(null)
const form = reactive<ProviderForm>(newForm())
const formSnapshot = ref('')

const formDirty = () => JSON.stringify(form) !== formSnapshot.value
async function guardDialog(done: () => void) {
  if (await confirmDiscard(formDirty)) done()
}

const rules: FormRules<ProviderForm> = {
  code: [{ required: true, message: '请输入供应商 code', trigger: 'blur' }],
  name: [{ required: true, message: '请输入供应商名称', trigger: 'blur' }],
  adapter: [{ required: true, message: '请输入适配器标识', trigger: 'blur' }],
  protocol: [{ required: true, message: '请选择默认接口协议', trigger: 'change' }],
  website: [{ validator: (_rule, value: string, callback) => {
    if (!value || isHttpUrl(value)) callback()
    else callback(new Error('请输入有效的 http 或 https 地址'))
  }, trigger: 'blur' }],
}

const filteredProviders = computed(() => {
  const needle = query.value.trim().toLowerCase()
  return list.items.value.filter(provider => {
    const matchesQuery = !needle || [provider.code, provider.name, provider.adapter, provider.remark || '']
      .some(value => value.toLowerCase().includes(needle))
    return matchesQuery && (!statusFilter.value || provider.status === statusFilter.value)
  })
})

function openCreate() {
  editingId.value = null
  Object.assign(form, newForm())
  formSnapshot.value = JSON.stringify(form)
  dialogVisible.value = true
}

function fillForm(provider: Provider) {
  Object.assign(form, {
    code: provider.code,
    name: provider.name,
    adapter: provider.adapter,
    protocol: provider.protocol || 'chat_completions',
    website: provider.website || '',
    status: provider.status,
    remark: provider.remark || '',
  })
  formSnapshot.value = JSON.stringify(form)
}

async function openEdit(provider: Provider) {
  editingId.value = provider.id
  // 先回读详情再填充表单；失败时回退列表行数据并提示。
  try {
    fillForm(await supplyApi.provider(provider.id))
  } catch (cause) {
    ElMessage.warning(`供应商详情加载失败，已按列表数据填充：${errorMessage(cause)}`)
    fillForm(provider)
  }
  dialogVisible.value = true
}

function toInput(): ProviderInput {
  return {
    code: form.code.trim(),
    name: form.name.trim(),
    adapter: form.adapter.trim(),
    protocol: form.protocol,
    website: form.website.trim() || null,
    status: form.status,
    remark: form.remark.trim() || null,
  }
}

async function submit() {
  if (submitting.value) return
  const valid = await formRef.value?.validate().catch(() => false)
  if (!valid) return
  submitting.value = true
  try {
    const input = toInput()
    if (editingId.value == null) await supplyApi.createProvider(input)
    else await supplyApi.updateProvider(editingId.value, input)
    ElMessage.success(editingId.value == null ? '供应商已创建' : '供应商已更新')
    dialogVisible.value = false
    await list.reload()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    submitting.value = false
  }
}

async function pause(provider: Provider) {
  if (actionId.value != null || !await confirmSupplyAction(`确认暂停供应商“${provider.name}”吗？暂停后其渠道不会参与路由。`)) return
  actionId.value = provider.id
  try {
    await supplyApi.pauseProvider(provider.id)
    ElMessage.success('供应商已暂停')
    await list.reload()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    actionId.value = null
  }
}

async function remove(provider: Provider) {
  if (actionId.value != null || !await confirmSupplyAction(`确认删除供应商“${provider.name}”吗？删除后无法恢复。`)) return
  actionId.value = provider.id
  try {
    await supplyApi.deleteProvider(provider.id)
    ElMessage.success('供应商已删除')
    await list.reload()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    actionId.value = null
  }
}
</script>

<template>
  <div class="page-stack">
    <PageHeader title="供应商" description="维护上游供应商及合作状态，供应商下挂渠道时只能暂停合作。">
      <el-button type="primary" @click="openCreate">新增供应商</el-button>
    </PageHeader>

    <ErrorState v-if="list.error.value" :message="list.error.value" @retry="list.reload" />

    <section class="panel" v-loading="list.loading.value">
      <div class="toolbar">
        <el-input v-model="query" clearable placeholder="搜索 code、名称或适配器" />
        <el-select v-model="statusFilter" clearable placeholder="全部状态">
          <el-option label="正常" value="active" />
          <el-option label="已暂停" value="paused" />
        </el-select>
        <span class="muted">共 {{ formatNumber(filteredProviders.length) }} 家</span>
      </div>

      <el-table :data="filteredProviders" row-key="id" stripe empty-text="暂无符合条件的供应商">
        <el-table-column label="供应商" min-width="190">
          <template #default="{ row }">
            <strong>{{ row.name }}</strong>
            <div class="muted">{{ row.code }}</div>
          </template>
        </el-table-column>
        <el-table-column prop="adapter" label="适配器" min-width="140" />
        <el-table-column label="默认接口协议" min-width="180"><template #default="{ row }">{{ protocolLabel(row.protocol) }}</template></el-table-column>
        <el-table-column label="余额" width="150" align="right">
          <template #default="{ row }"><span class="money">{{ formatMoney(row.balance) }}</span></template>
        </el-table-column>
        <el-table-column label="渠道数" width="100" align="right">
          <template #default="{ row }">{{ formatNumber(row.channel_count) }}</template>
        </el-table-column>
        <el-table-column label="状态" width="100"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
        <el-table-column label="更新时间" width="180"><template #default="{ row }">{{ formatDate(row.updated_at) }}</template></el-table-column>
        <el-table-column label="操作" width="220" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" :disabled="actionId != null" @click="openEdit(row)">编辑</el-button>
            <el-button v-if="row.status === 'active'" link type="warning" :loading="actionId === row.id" :disabled="actionId != null" @click="pause(row)">暂停</el-button>
            <el-button link type="danger" :loading="actionId === row.id" :disabled="actionId != null" @click="remove(row)">删除</el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <el-dialog v-model="dialogVisible" :title="editingId == null ? '新增供应商' : '编辑供应商'" width="560px" destroy-on-close :close-on-click-modal="false" :close-on-press-escape="!submitting" :show-close="!submitting" :before-close="guardDialog">
      <el-form ref="formRef" :model="form" :rules="rules" label-position="top" @submit.prevent="submit">
        <div class="detail-grid">
          <el-form-item label="供应商 code" prop="code">
            <el-input v-model="form.code" :disabled="editingId != null" placeholder="例如 openai" />
          </el-form-item>
          <el-form-item label="名称" prop="name"><el-input v-model="form.name" placeholder="供应商显示名称" /></el-form-item>
        </div>
        <div class="detail-grid">
          <el-form-item label="适配器" prop="adapter"><el-input v-model="form.adapter" placeholder="例如 openaicompat" /></el-form-item>
          <el-form-item label="状态" prop="status">
            <el-select v-model="form.status" style="width: 100%">
              <el-option label="正常" value="active" />
              <el-option label="已暂停" value="paused" />
            </el-select>
          </el-form-item>
        </div>
        <el-form-item label="默认接口协议" prop="protocol">
          <el-select v-model="form.protocol" aria-label="默认接口协议" aria-describedby="provider-protocol-help" style="width: 100%">
            <el-option v-for="option in protocolOptions" :key="option.value" :label="option.label" :value="option.value" />
          </el-select>
          <span id="provider-protocol-help" class="muted">未单独指定协议的渠道将继承此默认值。</span>
        </el-form-item>
        <el-form-item label="官网地址" prop="website"><el-input v-model="form.website" placeholder="https://example.com" /></el-form-item>
        <el-form-item label="备注" prop="remark"><el-input v-model="form.remark" type="textarea" :rows="3" maxlength="500" show-word-limit /></el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="submitting" @click="submit">保存</el-button>
      </template>
    </el-dialog>
  </div>
</template>
