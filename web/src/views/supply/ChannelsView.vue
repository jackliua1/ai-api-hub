<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'
import { errorMessage, formatDate, formatMoney, formatNumber } from '@/utils/format'
import type { Channel, ChannelInput, ChannelModel, ChannelModelInput, ChannelStatus } from '@/api/supply'
import { protocolLabel, protocolOptions, supplyApi } from '@/api/supply'
import { confirmDiscard } from '@/composables/dirtyConfirm'
import { confirmSupplyAction, useSupplyList } from './useSupplyList'

interface ChannelForm {
  name: string
  provider_id: number
  protocol: string
  base_url: string
  api_key: string
  weight: number
  priority: number
  timeout_ms: number
  rate_limit_rpm: number | null
  extra_headers: string
  status: ChannelStatus
}

interface MappingForm {
  platform_model: string
  upstream_model: string
  input_cost: number
  output_cost: number
  enabled: boolean
}

const newChannelForm = (): ChannelForm => ({
  name: '',
  provider_id: 0,
  protocol: '',
  base_url: '',
  api_key: '',
  weight: 100,
  priority: 100,
  timeout_ms: 30000,
  rate_limit_rpm: null,
  extra_headers: '',
  status: 'enabled',
})
const newMappingForm = (): MappingForm => ({
  platform_model: '',
  upstream_model: '',
  input_cost: 0,
  output_cost: 0,
  enabled: true,
})

const channels = useSupplyList(supplyApi.channels)
const providers = useSupplyList(supplyApi.providers)
const models = useSupplyList(supplyApi.models)
const query = ref('')
const providerFilter = ref<number | ''>('')
const statusFilter = ref<ChannelStatus | ''>('')
const dialogVisible = ref(false)
const formRef = ref<FormInstance>()
const editingId = ref<number | null>(null)
const submitting = ref(false)
const actionKey = ref('')
const form = reactive<ChannelForm>(newChannelForm())

const mappingDialogVisible = ref(false)
const mappingEditorVisible = ref(false)
const mappingFormRef = ref<FormInstance>()
const selectedChannel = ref<Channel | null>(null)
const mappings = ref<ChannelModel[]>([])
const mappingsLoading = ref(false)
const mappingsError = ref('')
const mappingSubmitting = ref(false)
const mappingEditingId = ref<number | null>(null)
const mappingForm = reactive<MappingForm>(newMappingForm())
const formSnapshot = ref(''), mappingSnapshot = ref('')
const formDirty = () => JSON.stringify(form) !== formSnapshot.value
const mappingDirty = () => JSON.stringify(mappingForm) !== mappingSnapshot.value
async function guardDialog(done: () => void) {
  if (await confirmDiscard(formDirty)) done()
}
async function guardMappingDialog(done: () => void) {
  if (await confirmDiscard(mappingDirty)) done()
}

const channelRules: FormRules<ChannelForm> = {
  name: [{ required: true, message: '请输入渠道名称', trigger: 'blur' }],
  provider_id: [{ required: true, type: 'number', min: 1, message: '请选择所属供应商', trigger: 'change' }],
  base_url: [{ required: true, message: '请输入 Base URL', trigger: 'blur' }],
  api_key: [{ validator: (_rule, value: string, callback) => {
    if (editingId.value == null && !value.trim()) callback(new Error('新渠道必须填写 API Key'))
    else callback()
  }, trigger: 'blur' }],
}
const mappingRules: FormRules<MappingForm> = {
  platform_model: [{ required: true, message: '请选择平台模型', trigger: 'change' }],
  upstream_model: [{ required: true, message: '请输入上游模型名', trigger: 'blur' }],
  input_cost: [{ required: true, type: 'number', min: 0, message: '请输入不小于 0 的进价', trigger: 'change' }],
  output_cost: [{ required: true, type: 'number', min: 0, message: '请输入不小于 0 的进价', trigger: 'change' }],
}

const providerName = (id: number) => providers.items.value.find(provider => provider.id === id)?.name || `供应商 #${id}`
function providerProtocolLabel(id: number): string {
  if (providers.error.value) return '暂无法确认'
  const provider = providers.items.value.find(provider => provider.id === id)
  if (provider) return protocolLabel(provider.protocol)
  return providers.loading.value ? '加载中' : '暂无法确认'
}
function effectiveProtocolLabel(channel: Channel): string {
  return channel.protocol ? protocolLabel(channel.protocol) : providerProtocolLabel(channel.provider_id)
}
const filteredChannels = computed(() => {
  const needle = query.value.trim().toLowerCase()
  return channels.items.value.filter(channel => {
    const provider = providerName(channel.provider_id).toLowerCase()
    const matchesQuery = !needle || [channel.name, channel.base_url, provider].some(value => value.toLowerCase().includes(needle))
    return matchesQuery && (!providerFilter.value || channel.provider_id === providerFilter.value)
      && (!statusFilter.value || channel.status === statusFilter.value)
  })
})

function headersText(value: Record<string, string> | null) {
  return value && Object.keys(value).length ? JSON.stringify(value, null, 2) : ''
}
function openCreate() {
  editingId.value = null
  Object.assign(form, newChannelForm())
  if (providers.items.value.length === 1) form.provider_id = providers.items.value[0].id
  formSnapshot.value = JSON.stringify(form)
  dialogVisible.value = true
}
function fillForm(channel: Channel) {
  Object.assign(form, {
    name: channel.name,
    provider_id: channel.provider_id,
    protocol: channel.protocol || '',
    base_url: channel.base_url,
    api_key: '',
    weight: channel.weight,
    priority: channel.priority,
    timeout_ms: channel.timeout_ms,
    rate_limit_rpm: channel.rate_limit_rpm,
    extra_headers: headersText(channel.extra_headers),
    status: channel.status,
  })
  formSnapshot.value = JSON.stringify(form)
}
async function openEdit(channel: Channel) {
  editingId.value = channel.id
  // 先回读详情再填充表单（详情不含 api_key，留空表示保留原密钥）；失败时回退列表行数据并提示。
  try {
    fillForm(await supplyApi.channel(channel.id))
  } catch (cause) {
    ElMessage.warning(`渠道详情加载失败，已按列表数据填充：${errorMessage(cause)}`)
    fillForm(channel)
  }
  dialogVisible.value = true
}
function parseHeaders(): Record<string, string> | null | undefined {
  if (!form.extra_headers.trim()) return null
  try {
    const parsed: unknown = JSON.parse(form.extra_headers)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error('必须是 JSON 对象')
    const entries = Object.entries(parsed)
    if (entries.some(([, value]) => typeof value !== 'string')) throw new Error('请求头值必须是字符串')
    return Object.fromEntries(entries) as Record<string, string>
  } catch (cause) {
    ElMessage.error(`Extra Headers JSON 无效：${errorMessage(cause)}`)
    return undefined
  }
}
function toChannelInput(): ChannelInput | undefined {
  const extraHeaders = parseHeaders()
  if (extraHeaders === undefined) return undefined
  return {
    name: form.name.trim(),
    provider_id: form.provider_id,
    protocol: form.protocol,
    base_url: form.base_url.trim(),
    api_key: form.api_key,
    weight: form.weight,
    priority: form.priority,
    timeout_ms: form.timeout_ms,
    rate_limit_rpm: form.rate_limit_rpm,
    extra_headers: extraHeaders,
    status: form.status,
  }
}
async function submit() {
  if (submitting.value) return
  const valid = await formRef.value?.validate().catch(() => false)
  if (!valid) return
  const input = toChannelInput()
  if (!input) return
  submitting.value = true
  try {
    if (editingId.value == null) await supplyApi.createChannel(input)
    else await supplyApi.updateChannel(editingId.value, input)
    ElMessage.success(editingId.value == null ? '渠道已创建' : '渠道已更新')
    dialogVisible.value = false
    await channels.reload()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    submitting.value = false
  }
}
async function remove(channel: Channel) {
  if (actionKey.value || !await confirmSupplyAction(`确认删除渠道“${channel.name}”吗？有调用记录的渠道只能停用。`)) return
  actionKey.value = `${channel.id}:delete`
  try {
    await supplyApi.deleteChannel(channel.id)
    ElMessage.success('渠道已删除')
    await channels.reload()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    actionKey.value = ''
  }
}
async function enable(channel: Channel) {
  if (actionKey.value) return
  actionKey.value = `${channel.id}:enable`
  try {
    await supplyApi.enableChannel(channel.id)
    ElMessage.success('渠道已启用，熔断状态已重置')
    await channels.reload()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    actionKey.value = ''
  }
}
async function test(channel: Channel) {
  if (actionKey.value) return
  actionKey.value = `${channel.id}:test`
  try {
    const result = await supplyApi.testChannel(channel.id)
    if (result.ok) ElMessage.success(`连通测试成功，耗时 ${result.latency_ms} ms`)
    else ElMessage.error(`连通测试失败${result.error ? `：${result.error}` : ''}`)
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    actionKey.value = ''
  }
}

async function openMappings(channel: Channel) {
  selectedChannel.value = channel
  mappingDialogVisible.value = true
  await loadMappings()
  if (!models.items.value.length && !models.loading.value) await models.reload()
}
async function loadMappings() {
  if (!selectedChannel.value) return
  mappingsLoading.value = true
  mappingsError.value = ''
  try {
    const page = await supplyApi.mappings(selectedChannel.value.id)
    mappings.value = page.items
  } catch (cause) {
    mappingsError.value = errorMessage(cause)
  } finally {
    mappingsLoading.value = false
  }
}
function openMappingCreate() {
  mappingEditingId.value = null
  Object.assign(mappingForm, newMappingForm())
  mappingSnapshot.value = JSON.stringify(mappingForm)
  mappingEditorVisible.value = true
}
function openMappingEdit(mapping: ChannelModel) {
  mappingEditingId.value = mapping.id
  Object.assign(mappingForm, {
    platform_model: mapping.platform_model,
    upstream_model: mapping.upstream_model,
    input_cost: mapping.input_cost,
    output_cost: mapping.output_cost,
    enabled: mapping.enabled,
  })
  mappingSnapshot.value = JSON.stringify(mappingForm)
  mappingEditorVisible.value = true
}
function toMappingInput(): ChannelModelInput | undefined {
  if (!selectedChannel.value) return undefined
  return {
    channel_id: selectedChannel.value.id,
    platform_model: mappingForm.platform_model.trim(),
    upstream_model: mappingForm.upstream_model.trim(),
    input_cost: mappingForm.input_cost,
    output_cost: mappingForm.output_cost,
    enabled: mappingForm.enabled,
  }
}
async function saveMapping() {
  const valid = await mappingFormRef.value?.validate().catch(() => false)
  const input = toMappingInput()
  if (!valid || !input || mappingSubmitting.value) return
  mappingSubmitting.value = true
  try {
    if (mappingEditingId.value == null) await supplyApi.createMapping(input)
    else await supplyApi.updateMapping(mappingEditingId.value, input)
    ElMessage.success(mappingEditingId.value == null ? '映射已创建' : '映射已更新')
    mappingEditorVisible.value = false
    await loadMappings()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    mappingSubmitting.value = false
  }
}
async function removeMapping(mapping: ChannelModel) {
  if (actionKey.value || !await confirmSupplyAction(`确认移除“${mapping.platform_model}”的渠道映射吗？`)) return
  actionKey.value = `mapping:${mapping.id}`
  try {
    await supplyApi.deleteMapping(mapping.id)
    ElMessage.success('映射已移除')
    await loadMappings()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    actionKey.value = ''
  }
}
async function toggleMapping(mapping: ChannelModel) {
  if (actionKey.value) return
  actionKey.value = `mapping:${mapping.id}`
  try {
    await supplyApi.updateMapping(mapping.id, {
      channel_id: mapping.channel_id,
      platform_model: mapping.platform_model,
      upstream_model: mapping.upstream_model,
      input_cost: mapping.input_cost,
      output_cost: mapping.output_cost,
      enabled: !mapping.enabled,
    })
    await loadMappings()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    actionKey.value = ''
  }
}
</script>

<template>
  <div class="page-stack">
    <PageHeader title="渠道与映射" description="管理上游访问渠道、连接测试和平台模型映射。API Key 只写入，编辑时留空即可保留原密钥。">
      <el-button type="primary" @click="openCreate">新增渠道</el-button>
    </PageHeader>

    <ErrorState v-if="channels.error.value" :message="channels.error.value" @retry="channels.reload" />
    <ErrorState v-if="providers.error.value" :message="`供应商列表加载失败：${providers.error.value}`" @retry="providers.reload" />

    <section class="panel" v-loading="channels.loading.value">
      <div class="toolbar">
        <el-input v-model="query" clearable placeholder="搜索渠道名、地址或供应商" />
        <el-select v-model="providerFilter" clearable filterable placeholder="全部供应商">
          <el-option v-for="provider in providers.items.value" :key="provider.id" :label="provider.name" :value="provider.id" />
        </el-select>
        <el-select v-model="statusFilter" clearable placeholder="全部状态">
          <el-option label="已启用" value="enabled" />
          <el-option label="已停用" value="disabled" />
          <el-option label="自动停用" value="auto_disabled" />
        </el-select>
        <span class="muted">共 {{ formatNumber(filteredChannels.length) }} 条</span>
      </div>

      <el-table :data="filteredChannels" row-key="id" stripe empty-text="暂无符合条件的渠道">
        <el-table-column label="渠道" min-width="190">
          <template #default="{ row }">
            <strong>{{ row.name }}</strong>
            <div class="muted">{{ providerName(row.provider_id) }}</div>
          </template>
        </el-table-column>
        <el-table-column label="有效接口协议" min-width="180">
          <template #default="{ row }">
            {{ effectiveProtocolLabel(row) }}
            <div class="muted">{{ row.protocol ? '渠道单独指定' : '继承供应商默认' }}</div>
          </template>
        </el-table-column>
        <el-table-column label="Base URL" min-width="220" show-overflow-tooltip><template #default="{ row }"><span class="muted">{{ row.base_url }}</span></template></el-table-column>
        <el-table-column label="权重 / 优先级" width="135"><template #default="{ row }">{{ row.weight }} / {{ row.priority }}</template></el-table-column>
        <el-table-column label="限流" width="105"><template #default="{ row }">{{ row.rate_limit_rpm == null ? '不限' : `${row.rate_limit_rpm} RPM` }}</template></el-table-column>
        <el-table-column label="状态" width="105"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
        <el-table-column label="更新时间" width="180"><template #default="{ row }">{{ formatDate(row.updated_at) }}</template></el-table-column>
        <el-table-column label="操作" width="360" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" :disabled="!!actionKey" @click="openEdit(row)">编辑</el-button>
            <el-button link type="primary" :disabled="!!actionKey" @click="openMappings(row)">模型映射</el-button>
            <el-button link type="success" :loading="actionKey === `${row.id}:test`" :disabled="!!actionKey" @click="test(row)">测试</el-button>
            <el-button v-if="row.status !== 'enabled'" link type="warning" :loading="actionKey === `${row.id}:enable`" :disabled="!!actionKey" @click="enable(row)">启用</el-button>
            <el-button link type="danger" :loading="actionKey === `${row.id}:delete`" :disabled="!!actionKey" @click="remove(row)">删除</el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <el-dialog v-model="dialogVisible" :title="editingId == null ? '新增渠道' : '编辑渠道'" width="680px" destroy-on-close :close-on-click-modal="false" :close-on-press-escape="!submitting" :show-close="!submitting" :before-close="guardDialog">
      <el-form ref="formRef" :model="form" :rules="channelRules" label-position="top" @submit.prevent="submit">
        <div class="form-section-title">基本信息</div>
        <div class="detail-grid">
          <el-form-item label="渠道名称" prop="name"><el-input v-model="form.name" placeholder="例如 OpenAI 主渠道" /></el-form-item>
          <el-form-item label="所属供应商" prop="provider_id">
            <el-select v-model="form.provider_id" filterable :disabled="editingId != null" placeholder="选择供应商" style="width: 100%">
              <el-option v-for="provider in providers.items.value" :key="provider.id" :label="`${provider.name} (${provider.code})`" :value="provider.id" />
            </el-select>
            <span v-if="editingId != null" class="muted">所属供应商创建后不可修改</span>
          </el-form-item>
        </div>
        <div class="form-section-title">接口协议</div>
        <el-form-item label="协议" prop="protocol">
          <el-select v-model="form.protocol" aria-label="接口协议" aria-describedby="channel-protocol-help" style="width: 100%">
            <el-option label="继承供应商默认" value="" />
            <el-option v-for="option in protocolOptions" :key="option.value" :label="option.label" :value="option.value" />
          </el-select>
          <span id="channel-protocol-help" class="muted" aria-live="polite">
            <template v-if="form.provider_id">当前供应商默认：{{ providerProtocolLabel(form.provider_id) }}。选择继承时，后续将跟随供应商默认协议。</template>
            <template v-else>选择供应商后可查看其默认协议；也可为渠道单独指定协议。</template>
          </span>
        </el-form-item>
        <div class="form-section-title">连接与密钥</div>
        <el-form-item label="Base URL" prop="base_url">
          <el-input v-model="form.base_url" aria-describedby="channel-base-url-help" placeholder="https://api.example.com/v1" />
          <span id="channel-base-url-help" class="muted">按上游文档填写基础地址，保留所需版本及代理路径前缀（如 /v1）。Chat Completions、Anthropic Messages、Responses 的标准端点分别为 /v1/chat/completions、/v1/messages、/v1/responses，请勿混用端点。</span>
        </el-form-item>
        <el-form-item label="API Key" prop="api_key">
          <el-input v-model="form.api_key" type="password" show-password autocomplete="new-password" :placeholder="editingId == null ? '新渠道必填' : '留空以保留现有密钥'" />
        </el-form-item>
        <el-form-item label="Extra Headers（JSON 对象）"><el-input v-model="form.extra_headers" type="textarea" :rows="4" placeholder='例如 {"X-Region":"cn"}' /></el-form-item>
        <div class="form-section-title">限流与权重</div>
        <div class="detail-grid">
          <el-form-item label="权重"><el-input-number v-model="form.weight" :min="1" :max="100000" style="width: 100%" /></el-form-item>
          <el-form-item label="优先级"><el-input-number v-model="form.priority" :min="1" :max="100000" style="width: 100%" /></el-form-item>
        </div>
        <div class="detail-grid">
          <el-form-item label="超时（毫秒）"><el-input-number v-model="form.timeout_ms" :min="1" :max="600000" style="width: 100%" /></el-form-item>
          <el-form-item label="限流（RPM）"><el-input-number v-model="form.rate_limit_rpm" :min="1" :max="10000000" :controls="false" placeholder="留空表示不限" style="width: 100%" /></el-form-item>
        </div>
        <div class="detail-grid">
          <el-form-item label="状态"><el-select v-model="form.status" style="width: 100%"><el-option label="已启用" value="enabled" /><el-option label="已停用" value="disabled" /><el-option label="自动停用" value="auto_disabled" /></el-select></el-form-item>
          <div />
        </div>
      </el-form>
      <template #footer><el-button @click="dialogVisible = false">取消</el-button><el-button type="primary" :loading="submitting" @click="submit">保存</el-button></template>
    </el-dialog>

    <el-dialog v-model="mappingDialogVisible" :title="selectedChannel ? `模型映射 · ${selectedChannel.name}` : '模型映射'" width="900px" append-to-body destroy-on-close>
      <ErrorState v-if="mappingsError" :message="mappingsError" @retry="loadMappings" />
      <div v-else v-loading="mappingsLoading">
        <div class="toolbar" style="justify-content: flex-end; margin-bottom: 12px"><el-button type="primary" @click="openMappingCreate">新增映射</el-button></div>
        <el-table :data="mappings" row-key="id" empty-text="该渠道暂无模型映射">
          <el-table-column prop="platform_model" label="平台模型" min-width="160" />
          <el-table-column prop="upstream_model" label="上游模型" min-width="160" />
          <el-table-column label="进价（元/百万 token）" min-width="180" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.input_cost) }} / {{ formatMoney(row.output_cost) }}</span></template></el-table-column>
          <el-table-column label="状态" width="95"><template #default="{ row }"><StatusTag :value="row.enabled ? 'enabled' : 'disabled'" /></template></el-table-column>
          <el-table-column label="操作" width="190" fixed="right">
            <template #default="{ row }">
              <el-button link type="primary" @click="openMappingEdit(row)">编辑</el-button>
              <el-button link type="warning" :loading="actionKey === `mapping:${row.id}`" @click="toggleMapping(row)">{{ row.enabled ? '停用' : '启用' }}</el-button>
              <el-button link type="danger" :loading="actionKey === `mapping:${row.id}`" @click="removeMapping(row)">删除</el-button>
            </template>
          </el-table-column>
        </el-table>
      </div>
    </el-dialog>

    <el-dialog v-model="mappingEditorVisible" :title="mappingEditingId == null ? '新增模型映射' : '编辑模型映射'" width="560px" append-to-body destroy-on-close :close-on-click-modal="false" :close-on-press-escape="!mappingSubmitting" :show-close="!mappingSubmitting" :before-close="guardMappingDialog">
      <el-form ref="mappingFormRef" :model="mappingForm" :rules="mappingRules" label-position="top">
        <el-form-item label="平台模型" prop="platform_model">
          <el-select v-model="mappingForm.platform_model" filterable :disabled="mappingEditingId != null" placeholder="选择已定价模型" style="width: 100%">
            <el-option v-for="model in models.items.value" :key="model.model" :label="model.model" :value="model.model" />
          </el-select>
          <span v-if="models.error.value" class="danger-text">模型列表加载失败：{{ models.error.value }}</span>
          <span v-else class="muted">平台模型必须先在模型页面定价。</span>
        </el-form-item>
        <el-form-item label="上游模型" prop="upstream_model"><el-input v-model="mappingForm.upstream_model" placeholder="供应商实际接收的模型名" /></el-form-item>
        <div class="detail-grid">
          <el-form-item label="输入进价（元/百万 token）" prop="input_cost"><el-input-number v-model="mappingForm.input_cost" :min="0" :precision="6" :step="0.000001" style="width: 100%" /></el-form-item>
          <el-form-item label="输出进价（元/百万 token）" prop="output_cost"><el-input-number v-model="mappingForm.output_cost" :min="0" :precision="6" :step="0.000001" style="width: 100%" /></el-form-item>
        </div>
        <el-form-item label="状态"><el-switch v-model="mappingForm.enabled" active-text="启用" inactive-text="停用" /></el-form-item>
      </el-form>
      <template #footer><el-button @click="mappingEditorVisible = false">取消</el-button><el-button type="primary" :loading="mappingSubmitting" @click="saveMapping">保存</el-button></template>
    </el-dialog>
  </div>
</template>
