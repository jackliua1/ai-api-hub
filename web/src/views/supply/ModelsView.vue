<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { Plus, Refresh } from '@element-plus/icons-vue'
import { supplyApi, type Channel, type ModelInput, type PlatformModel, type SaleStatus } from '@/api/supply'
import { errorMessage, formatDate, formatMoney } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'
import { confirmSupplyAction, useSupplyList } from './useSupplyList'
import { confirmDiscard } from '@/composables/dirtyConfirm'
import { ModelBindingSyncError, useModelBindings } from './useModelBindings'

const models = useSupplyList(supplyApi.models, false)
const channels = useSupplyList(supplyApi.channels, false)
const providers = useSupplyList(supplyApi.providers, false)
const bindings = useModelBindings()
const modelItems = models.items
const modelLoading = models.loading
const modelError = models.error
const channelItems = channels.items
const channelsLoading = channels.loading
const channelsError = channels.error
const providerItems = providers.items
const providersLoading = providers.loading
const providersError = providers.error
const bindingDrafts = bindings.drafts
const bindingAllRows = bindings.allRows
const bindingLoading = bindings.loading
const bindingError = bindings.error
const bindingReady = bindings.ready
const bindingModelLoaded = bindings.modelLoaded
const query = ref('')
const status = ref<SaleStatus | ''>('')
const page = ref(1)
const size = ref(20)
const dialog = ref(false)
const editing = ref<string>()
const modelDraftCreated = ref(false)
const saving = ref(false)
const acting = ref(false)
const form = ref<FormInstance>()
const values = reactive<ModelInput>({ model: '', input_sale: 0, output_sale: 0, description: '', status: 'off' })
const original = ref<PlatformModel | null>(null)
const valuesSnapshot = ref(''), draftsSnapshot = ref('')
const draftsFingerprint = () => JSON.stringify(bindings.drafts.value.map(row => ({
  channel_id: row.channel_id, upstream_model: row.upstream_model,
  input_cost: row.input_cost, output_cost: row.output_cost, enabled: row.enabled,
})))
const formDirty = () => JSON.stringify(values) !== valuesSnapshot.value || draftsFingerprint() !== draftsSnapshot.value
async function guardDialog(done: () => void) {
  if (await confirmDiscard(formDirty)) done()
}

const filtered = computed(() => modelItems.value.filter(row => (!status.value || row.status === status.value) && `${row.model} ${row.description || ''}`.toLowerCase().includes(query.value.trim().toLowerCase())))
const visible = computed(() => filtered.value.slice((page.value - 1) * size.value, page.value * size.value))
const providerById = computed(() => new Map(providerItems.value.map(provider => [provider.id, provider])))
const channelById = computed(() => new Map(channelItems.value.map(channel => [channel.id, channel])))
const selectedChannelIds = computed({
  get: () => bindingDrafts.value.map(binding => binding.channel_id),
  set: (ids: number[]) => {
    if (!saving.value && bindingReady.value && bindingModelLoaded.value && !bindingLoading.value) bindings.reconcileSelection(ids, values.model)
  },
})
const availableChannelIds = computed(() => new Set(channelItems.value
  .filter(channel => channel.status === 'enabled' && providerById.value.get(channel.provider_id)?.status === 'active')
  .map(channel => channel.id)))
const supplyLoading = computed(() => modelLoading.value || channelsLoading.value || providersLoading.value)
const supplyError = computed(() => modelError.value || channelsError.value || providersError.value)
const bindingValidation = computed(() => bindings.validate(channelItems.value, values.status === 'on', availableChannelIds.value))
const bindingPriceFloor = computed(() => bindings.desiredCostEnvelope())
const bindingRowsByModel = computed(() => {
  const result = new Map<string, typeof bindingAllRows.value>()
  for (const row of bindingAllRows.value) {
    const current = result.get(row.platform_model) || []
    current.push(row)
    result.set(row.platform_model, current)
  }
  return result
})

watch([query, status, size], () => { page.value = 1 })
watch(() => values.model, model => bindings.updatePlatformModel(model), { flush: 'sync' })
const rules: FormRules = {
  model: [{ required: true, whitespace: true, message: '请输入平台模型标识', trigger: 'blur' }],
  input_sale: [{ type: 'number', required: true, min: 0, message: '输入售价须为非负金额', trigger: 'change' }],
  output_sale: [{ type: 'number', required: true, min: 0, message: '输出售价须为非负金额', trigger: 'change' }],
}

function body(row: ModelInput): ModelInput {
  return { model: row.model.trim(), input_sale: row.input_sale, output_sale: row.output_sale, description: row.description?.trim() || null, status: row.status }
}

function channelLabel(channel: Channel) {
  const provider = providerById.value.get(channel.provider_id)
  const providerState = provider ? (provider.status === 'active' ? '供应商正常' : '供应商暂停') : '供应商状态未知'
  const channelState = channel.status === 'enabled' ? '渠道启用' : channel.status === 'disabled' ? '渠道停用' : '自动停用'
  return `${channel.name} · ${provider?.name || `供应商 #${channel.provider_id}`}（${channelState}，${providerState}）`
}

function bindingChannelLabel(channelId: number) {
  const channel = channelById.value.get(channelId)
  return channel ? channelLabel(channel) : `渠道 #${channelId}（渠道已不存在）`
}

function modelBindingRows(row: PlatformModel) {
  return bindingRowsByModel.value.get(row.model) || []
}

function bindingSummary(row: PlatformModel) {
  if (bindingError.value) return { text: '状态未知', type: 'warning' as const }
  if (bindingLoading.value || !bindingReady.value) return { text: '加载中', type: 'info' as const }
  const rows = modelBindingRows(row)
  const available = rows.filter(mapping => mapping.enabled && availableChannelIds.value.has(mapping.channel_id)).length
  if (!rows.length) return { text: '未绑定', type: 'danger' as const }
  return { text: `${rows.length} 条绑定 · ${available} 条可用`, type: available ? 'success' as const : 'warning' as const }
}

async function refreshSupply() {
  const results = await Promise.all([models.reload(), channels.reload(), providers.reload()])
  if (results.some(result => !result)) {
    bindings.setLoadError('渠道、供应商或模型列表加载失败，请重试')
    return false
  }
  return bindings.loadAll(channelItems.value)
}

async function edit(row?: PlatformModel) {
  if (saving.value) return
  editing.value = row?.model
  modelDraftCreated.value = false
  original.value = row || null
  Object.assign(values, row ? body(row) : { model: '', input_sale: 0, output_sale: 0, description: '', status: 'off' })
  bindings.startNew()
  form.value?.clearValidate()
  dialog.value = true
  if (!channelItems.value.length && !providerItems.value.length && !modelItems.value.length) await refreshSupply()
  if (row) {
    await bindings.loadModel(channelItems.value, row.model)
  }
  valuesSnapshot.value = JSON.stringify(values)
  draftsSnapshot.value = draftsFingerprint()
}

function closeDialog() {
  if (!saving.value) dialog.value = false
}

function onSizeChange() {
  page.value = 1
}

async function retryBindings() {
  if (saving.value) return
  if (!await refreshSupply()) return
  if (editing.value && !modelDraftCreated.value) await bindings.loadModel(channelItems.value, editing.value)
  else bindingModelLoaded.value = true
}

function ensureCanPublish() {
  if (values.status !== 'on') return true
  if (channelsLoading.value || providersLoading.value || channelsError.value || providersError.value) {
    ElMessage.error('渠道或供应商状态尚未加载完成，不能上架；可先保存为下架草稿')
    return false
  }
  if (bindingValidation.value.error) {
    ElMessage.error(bindingValidation.value.error)
    return false
  }
  return bindingValidation.value.availableEnabledCount > 0
}

function validateSaleFloor(desired: ModelInput) {
  if (bindingValidation.value.availableEnabledCount === 0) return ''
  const floor = bindingPriceFloor.value
  if (desired.input_sale < floor.input) return `输入售价不得低于可用映射中的最高进价 ${formatMoney(floor.input)} 元/百万 tokens`
  if (desired.output_sale < floor.output) return `输出售价不得低于可用映射中的最高进价 ${formatMoney(floor.output)} 元/百万 tokens`
  return ''
}

function temporaryInput(desired: ModelInput): ModelInput {
  const envelope = bindings.costEnvelope()
  return {
    ...desired,
    input_sale: Math.max(desired.input_sale, original.value?.input_cost || 0, envelope.input),
    output_sale: Math.max(desired.output_sale, original.value?.output_cost || 0, envelope.output),
    status: 'off',
  }
}

async function save() {
  if (saving.value || !await form.value?.validate().catch(() => false)) return
  const desired = body(values)
  if (!desired.model) return
  if (editing.value && !bindingModelLoaded.value) {
    ElMessage.error('正在加载该模型的渠道绑定，加载完成前不能保存，请稍后重试')
    return
  }
  if (!ensureCanPublish()) return
  if (bindings.ready.value) {
    const draftValidation = bindings.validate(channelItems.value, false, availableChannelIds.value)
    if (draftValidation.error) {
      ElMessage.error(draftValidation.error)
      return
    }
  } else if (desired.status === 'on') {
    ElMessage.error('渠道绑定尚未加载完成，不能上架；请重试绑定加载或保存为下架草稿')
    return
  }
  const saleError = validateSaleFloor(desired)
  if (saleError) {
    ElMessage.error(saleError)
    return
  }

  saving.value = true
  let modelSaved = false
  let bindingSaved = false
  try {
    const temporary = temporaryInput(desired)
    if (!editing.value) {
      await supplyApi.createModel(temporary)
      editing.value = desired.model
      modelDraftCreated.value = true
    } else {
      await supplyApi.updateModel(editing.value, temporary)
    }
    modelSaved = true

    if (bindingReady.value) {
      await bindings.sync(desired.model)
      bindingSaved = true
    }

    await supplyApi.updateModel(desired.model, desired)
    ElMessage.success(desired.status === 'on' ? '模型及渠道绑定已保存并上架' : '模型及渠道绑定已保存')
    dialog.value = false
    await refreshSupply()
    page.value = Math.min(page.value, Math.max(1, Math.ceil(filtered.value.length / size.value)))
  } catch (cause) {
    if (cause instanceof ModelBindingSyncError) {
      ElMessage.warning(`模型已保存为下架草稿，但${cause.message}。已完成 ${cause.progress.created.length + cause.progress.updated.length + cause.progress.deleted.length} 条操作，可修正后重试，已完成项不会重复提交。`)
    } else if (modelSaved && bindingSaved) {
      ElMessage.warning(`模型及渠道绑定已保存为下架草稿，但最终售价/上架保存失败：${errorMessage(cause)}。可继续重试，当前弹窗中的渠道绑定会保留。`)
    } else if (modelSaved && !bindingSaved) {
      ElMessage.warning(`模型已保存为下架草稿，但${errorMessage(cause)}。请修正渠道绑定后重试，已保存的模型不会重复创建。`)
    } else {
      ElMessage.error(errorMessage(cause))
    }
  } finally {
    saving.value = false
  }
}

async function toggle(row: PlatformModel) {
  if (acting.value || saving.value) return
  const next = row.status === 'on' ? 'off' : 'on'
  if (next === 'on') {
    if (bindingError.value || bindingLoading.value || !bindingReady.value) {
      ElMessage.error('渠道绑定状态尚未加载完成，不能上架；请先刷新')
      return
    }
    const rows = modelBindingRows(row)
    const available = rows.filter(mapping => mapping.enabled && availableChannelIds.value.has(mapping.channel_id)).length
    if (!available) {
      ElMessage.error('该模型没有可用的启用渠道映射，不能上架')
      return
    }
  }
  acting.value = true
  try {
    if (!await confirmSupplyAction(`确认${next === 'on' ? '上架' : '下架'}模型“${row.model}”？`, '变更模型状态')) return
    await supplyApi.updateModel(row.model, { ...body(row), status: next })
    ElMessage.success('模型状态已更新')
    await models.reload()
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
    await models.reload()
  } finally {
    acting.value = false
  }
}

async function remove(row: PlatformModel) {
  if (acting.value) return
  acting.value = true
  try {
    if (!await confirmSupplyAction(`删除模型“${row.model}”后无法恢复。存在渠道映射或用量记录的模型请使用下架。`, '删除模型')) return
    await supplyApi.deleteModel(row.model)
    ElMessage.success('模型已删除')
    await refreshSupply()
    page.value = Math.min(page.value, Math.max(1, Math.ceil(filtered.value.length / size.value)))
  } catch (cause) {
    ElMessage.error(errorMessage(cause))
  } finally {
    acting.value = false
  }
}

onMounted(() => { void refreshSupply() })
</script>
<template>
  <div class="page-stack">
    <PageHeader title="平台模型" description="管理对外模型标识、售价、渠道绑定与上下架状态 · 单价单位：元/百万 tokens">
      <el-button :icon="Refresh" :loading="supplyLoading" @click="refreshSupply">刷新</el-button>
      <el-button type="primary" :icon="Plus" :disabled="saving" @click="edit()">新增模型</el-button>
    </PageHeader>
    <ErrorState v-if="supplyError" :message="supplyError" @retry="refreshSupply" />
    <section class="panel">
      <div class="toolbar"><el-input v-model="query" clearable placeholder="搜索模型标识或说明" /><el-select v-model="status" aria-label="上架状态"><el-option label="全部状态" value="" /><el-option label="已上架" value="on" /><el-option label="已下架" value="off" /></el-select><span class="muted">共 {{ filtered.length }} 个模型</span></div>
      <el-table :data="visible" v-loading="modelLoading" row-key="model" stripe empty-text="暂无模型，点击右上角新增模型">
        <el-table-column label="平台模型" min-width="220" show-overflow-tooltip><template #default="{ row }"><strong>{{ row.model }}</strong><div class="muted">{{ row.description || '暂无说明' }}</div></template></el-table-column>
        <el-table-column label="输入售价" min-width="140" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.input_sale) }}</span></template></el-table-column>
        <el-table-column label="输出售价" min-width="140" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.output_sale) }}</span></template></el-table-column>
        <el-table-column label="最高进货价 · 输入/输出" min-width="235" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.input_cost) }} / {{ formatMoney(row.output_cost) }}</span></template></el-table-column>
        <el-table-column label="渠道绑定" min-width="165"><template #default="{ row }"><el-tag :type="bindingSummary(row).type" effect="light" size="small">{{ bindingSummary(row).text }}</el-tag></template></el-table-column>
        <el-table-column label="状态" width="100"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
        <el-table-column label="更新时间" min-width="180"><template #default="{ row }">{{ formatDate(row.updated_at) }}</template></el-table-column>
        <el-table-column label="操作" width="190" fixed="right"><template #default="{ row }"><el-button type="primary" link :disabled="acting || saving" @click="edit(row)">编辑</el-button><el-button type="warning" link :disabled="acting || saving" @click="toggle(row)">{{ row.status === 'on' ? '下架' : '上架' }}</el-button><el-button type="danger" link :disabled="acting || saving" @click="remove(row)">删除</el-button></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :page-sizes="[20, 50, 100]" :total="filtered.length" layout="total, sizes, prev, pager, next" @size-change="onSizeChange" /></div>
    </section>
    <el-dialog v-model="dialog" :title="editing ? '编辑平台模型与渠道绑定' : '新增平台模型与渠道绑定'" width="900px" :close-on-click-modal="false" :show-close="!saving" :close-on-press-escape="!saving" :before-close="guardDialog" @close="closeDialog">
      <el-form ref="form" :model="values" :rules="rules" label-position="top" :disabled="saving" @submit.prevent="save">
        <div class="form-section-title">模型信息</div>
        <el-form-item label="平台模型标识" prop="model"><el-input v-model="values.model" :disabled="!!editing" placeholder="如 deepseek-chat，与客户调用的 model 一致" /></el-form-item>
        <div class="detail-grid"><el-form-item label="输入售价 · 元/百万 tokens" prop="input_sale"><el-input-number v-model="values.input_sale" :precision="6" :min="0" :step="0.1" controls-position="right" /></el-form-item><el-form-item label="输出售价 · 元/百万 tokens" prop="output_sale"><el-input-number v-model="values.output_sale" :precision="6" :min="0" :step="0.1" controls-position="right" /></el-form-item></div>
        <el-form-item label="说明"><el-input v-model="values.description" type="textarea" :rows="3" /></el-form-item>
        <el-form-item label="上架状态"><el-radio-group v-model="values.status"><el-radio value="on">上架</el-radio><el-radio value="off">下架草稿</el-radio></el-radio-group></el-form-item>
        <div class="form-section-title">渠道绑定</div>
        <el-form-item label="选择渠道">
          <el-select v-model="selectedChannelIds" aria-label="选择渠道" multiple filterable collapse-tags collapse-tags-tooltip :loading="channelsLoading || bindingLoading" :disabled="saving || channelsLoading || bindingLoading || !!channelsError || !!bindingError || !bindingReady || !bindingModelLoaded" no-data-text="暂无渠道，请先创建渠道" no-match-text="未找到匹配渠道" placeholder="搜索并选择一个或多个渠道" class="channel-multiselect">
            <el-option v-for="channel in channelItems" :key="channel.id" :label="channelLabel(channel)" :value="channel.id" />
          </el-select>
        </el-form-item>
        <div class="detail-grid"><el-form-item label="输入售价 · 元/百万 tokens" prop="input_sale"><el-input-number v-model="values.input_sale" :precision="6" :min="0" :step="0.1" controls-position="right" /></el-form-item><el-form-item label="输出售价 · 元/百万 tokens" prop="output_sale"><el-input-number v-model="values.output_sale" :precision="6" :min="0" :step="0.1" controls-position="right" /></el-form-item></div>
        <el-form-item label="说明"><el-input v-model="values.description" type="textarea" :rows="3" /></el-form-item>
        <el-form-item label="上架状态"><el-radio-group v-model="values.status"><el-radio value="on">上架</el-radio><el-radio value="off">下架草稿</el-radio></el-radio-group></el-form-item>

        <section class="binding-editor">
          <div class="binding-editor__heading"><div><h3>渠道绑定明细</h3><div class="muted">为所选渠道分别设置上游模型别名和进货价；停用渠道可以保存映射，但不能满足上架条件。</div></div></div>
          <el-alert v-if="channelsError" title="渠道列表加载失败，无法选择渠道" :description="channelsError" type="error" :closable="false" show-icon><template #default><el-button link type="primary" :disabled="saving" @click="retryBindings">重试加载渠道和绑定</el-button></template></el-alert>
          <el-alert v-else-if="bindingError" title="渠道绑定加载失败，不能安全保存现有映射" :description="bindingError" type="error" :closable="false" show-icon><template #default><el-button link type="primary" :disabled="saving" @click="retryBindings">重试加载绑定</el-button></template></el-alert>
          <el-alert v-else-if="!channelsLoading && !channelItems.length" title="当前没有渠道" description="可以保存为下架草稿；请先在“渠道与映射”页面创建并启用渠道，再回来完成绑定和上架。" type="warning" :closable="false" show-icon />
          <div v-if="bindingDrafts.length" class="binding-editor__rows">
            <div v-for="binding in bindingDrafts" :key="binding.key" class="binding-row">
              <strong class="binding-row__channel">{{ bindingChannelLabel(binding.channel_id) }}</strong>
              <el-input :model-value="binding.upstream_model" :aria-label="`${bindingChannelLabel(binding.channel_id)} 上游模型别名`" placeholder="上游模型别名" @update:model-value="bindings.setUpstreamModel(binding, $event)" />
              <el-input-number v-model="binding.input_cost" :aria-label="`${bindingChannelLabel(binding.channel_id)} 输入进价`" :precision="6" :min="0" :step="0.000001" controls-position="right" placeholder="输入进价" />
              <el-input-number v-model="binding.output_cost" :aria-label="`${bindingChannelLabel(binding.channel_id)} 输出进价`" :precision="6" :min="0" :step="0.000001" controls-position="right" placeholder="输出进价" />
              <el-switch v-model="binding.enabled" :aria-label="`${bindingChannelLabel(binding.channel_id)} 映射状态`" active-text="启用" inactive-text="停用" />
            </div>
          </div>
          <el-empty v-else-if="!bindingLoading && bindingReady" description="请选择至少一个渠道以配置映射" :image-size="60" />
          <div v-if="bindingDrafts.length && bindingValidation.error" class="danger-text binding-editor__hint">{{ bindingValidation.error }}</div>
        </section>
        <el-alert title="保存会先以安全的下架价格保存模型，再逐条同步渠道绑定，最后按选择的状态保存；中途失败会保留下架草稿并支持重试。" type="info" :closable="false" show-icon />
      </el-form>
      <template #footer><el-button :disabled="saving" @click="closeDialog">取消</el-button><el-button type="primary" :loading="saving" @click="save">保存模型与绑定</el-button></template>
    </el-dialog>
  </div>
</template>
<style scoped>
.detail-grid :deep(.el-input-number),
.channel-multiselect { width: 100%; }
.binding-editor { margin: 20px 0; padding: 16px; border: 1px solid var(--line); border-radius: 8px; background: var(--surface-soft); }
.binding-editor__heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; margin-bottom: 14px; }
.binding-editor__heading h3 { margin-bottom: 6px; }
.binding-editor__rows { display: flex; flex-direction: column; gap: 10px; }
.binding-row { display: grid; grid-template-columns: minmax(150px, 1.15fr) minmax(150px, 1.2fr) minmax(120px, 1fr) minmax(120px, 1fr) auto; gap: 8px; align-items: center; }
.binding-row__channel { overflow-wrap: anywhere; }
.binding-row :deep(.el-input-number) { width: 100%; }
.binding-editor__hint { margin-top: 12px; }
@media (max-width: 1100px) { .binding-row { grid-template-columns: repeat(2, minmax(0, 1fr)); } .binding-row .el-switch { justify-self: start; } }
</style>
