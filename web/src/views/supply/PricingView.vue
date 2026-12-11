<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { Plus, Refresh } from '@element-plus/icons-vue'
import { supplyApi, type ModelInput, type PlatformModel, type PriceRule, type PriceRuleInput } from '@/api/supply'
import { confirmDiscard } from '@/composables/dirtyConfirm'
import { errorMessage, formatMoney } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'
import { confirmSupplyAction } from './useSupplyList'

const prices = ref<PlatformModel[]>([]), rules = ref<PriceRule[]>([]), originals = ref(new Map<string, string>())
const loading = ref(false), savingPrices = ref(false), error = ref(''), tab = ref('prices'), query = ref('')
const priceInput = (row: PlatformModel): ModelInput => ({ model: row.model, input_sale: row.input_sale, output_sale: row.output_sale, description: row.description, status: row.status })
const changed = computed(() => prices.value.filter(row => JSON.stringify(priceInput(row)) !== originals.value.get(row.model)))
const visiblePrices = computed(() => prices.value.filter(row => row.model.toLowerCase().includes(query.value.trim().toLowerCase())))
const visibleRules = computed(() => rules.value.filter(row => `${row.model_name} ${row.label || ''}`.toLowerCase().includes(query.value.trim().toLowerCase())))
const dialog = ref(false), editing = ref<number>(), savingRule = ref(false), acting = ref(false), form = ref<FormInstance>()
const formError = ref(''), formSnapshot = ref('')
const formDirty = () => JSON.stringify(values) !== formSnapshot.value
async function guardDialog(done: () => void) {
  if (await confirmDiscard(formDirty)) done()
}
const weekdays = ['周一', '周二', '周三', '周四', '周五', '周六', '周日']
const values = reactive({ model_name: '', label: '', start_time: '18:00', end_time: '23:00', weekdays: [] as number[], sale_multiplier: 1, cost_multiplier: 1, effective_from: '', effective_to: '', status: 'on' as 'on' | 'off' })
const validation: FormRules = {
  model_name: [{ required: true, message: '请选择平台模型', trigger: 'change' }],
  start_time: [{ required: true, pattern: /^\d{2}:\d{2}$/, message: '请选择开始时间', trigger: 'change' }],
  end_time: [{ required: true, pattern: /^\d{2}:\d{2}$/, message: '请选择结束时间', trigger: 'change' }],
  sale_multiplier: [{ type: 'number', required: true, min: 1, message: '销售倍率须大于等于 1', trigger: 'change' }],
  cost_multiplier: [{ type: 'number', required: true, min: 1, message: '成本倍率须大于等于 1', trigger: 'change' }],
}
let generation = 0
async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const [sale, multiplier] = await Promise.all([supplyApi.prices(), supplyApi.rules()])
    if (current !== generation) return
    prices.value = sale.items
    originals.value = new Map(sale.items.map(row => [row.model, JSON.stringify(priceInput(row))]))
    rules.value = multiplier.items
  } catch (cause) { if (current === generation) error.value = errorMessage(cause) }
  finally { if (current === generation) loading.value = false }
}
async function reload() {
  if (changed.value.length && !await confirmSupplyAction('重新读取会放弃尚未保存的售价修改，是否继续？', '重新读取')) return
  await load()
}
async function savePrices() {
  if (savingPrices.value || !changed.value.length) return
  const batch = changed.value.map(priceInput)
  if (batch.some(row => !Number.isFinite(row.input_sale) || !Number.isFinite(row.output_sale) || row.input_sale < 0 || row.output_sale < 0)) {
    ElMessage.error('输入、输出售价均须填写非负金额'); return
  }
  savingPrices.value = true
  try {
    if (!await confirmSupplyAction(`将修改 ${batch.length} 个模型的基础售价，请确认后保存。`, '确认调整售价')) return
    await supplyApi.putPrices(batch); ElMessage.success('售价已保存'); await load()
  } catch (cause) { ElMessage.error(`${errorMessage(cause)}；请核对重新读取的售价`); await load() }
  finally { savingPrices.value = false }
}
const utcInput = (value: string | null) => value ? new Date(value).toISOString().slice(0, 16) : ''
function edit(row?: PriceRule) {
  editing.value = row?.id
  Object.assign(values, row ? { ...row, label: row.label || '', weekdays: [...row.weekdays], effective_from: utcInput(row.effective_from), effective_to: utcInput(row.effective_to) } : { model_name: '', label: '', start_time: '18:00', end_time: '23:00', weekdays: [], sale_multiplier: 1, cost_multiplier: 1, effective_from: '', effective_to: '', status: 'on' })
  form.value?.clearValidate()
  formError.value = ''
  formSnapshot.value = JSON.stringify(values)
  dialog.value = true
}
function ruleBody(): PriceRuleInput {
  return { model_name: values.model_name, label: values.label.trim() || null, start_time: values.start_time, end_time: values.end_time, weekdays: [...values.weekdays], sale_multiplier: values.sale_multiplier, cost_multiplier: values.cost_multiplier, effective_from: values.effective_from ? new Date(`${values.effective_from}Z`).toISOString() : null, effective_to: values.effective_to ? new Date(`${values.effective_to}Z`).toISOString() : null, status: values.status }
}
async function saveRule() {
  if (savingRule.value || !await form.value?.validate().catch(() => false)) return
  formError.value = ''
  if (values.start_time === values.end_time) { formError.value = '开始和结束时间不能相同'; return }
  if (values.effective_from && values.effective_to && values.effective_to <= values.effective_from) { formError.value = '生效终点须晚于生效起点'; return }
  savingRule.value = true
  try {
    const body = ruleBody()
    if (editing.value) await supplyApi.updateRule(editing.value, body)
    else await supplyApi.createRule(body)
    ElMessage.success('倍率规则已保存'); dialog.value = false; await load()
  } catch (cause) { formError.value = errorMessage(cause) }
  finally { savingRule.value = false }
}
async function changeRule(row: PriceRule, remove = false) {
  if (acting.value) return
  acting.value = true
  try {
    if (!await confirmSupplyAction(remove ? `删除“${row.label || row.model_name}”的倍率规则？删除后无法恢复。` : `确认${row.status === 'on' ? '停用' : '启用'}该倍率规则？`, '倍率规则')) return
    if (remove) await supplyApi.deleteRule(row.id)
    else await supplyApi.updateRule(row.id, { ...row, status: row.status === 'on' ? 'off' : 'on' })
    ElMessage.success('倍率规则已更新'); await load()
  } catch (cause) { ElMessage.error(errorMessage(cause)); await load() }
  finally { acting.value = false }
}
onMounted(load)
</script>
<template>
  <div class="page-stack">
    <PageHeader title="定价与倍率" description="管理基础销售单价与每日时段倍率 · 金额单位：元/百万 tokens"><el-button :icon="Refresh" :loading="loading" :disabled="savingPrices || savingRule" @click="reload">重新读取</el-button><el-button v-if="tab === 'prices'" type="primary" :disabled="!changed.length || loading" :loading="savingPrices" @click="savePrices">保存售价{{ changed.length ? `（${changed.length}）` : '' }}</el-button><el-button v-else type="primary" :icon="Plus" :disabled="!prices.length || loading" @click="edit()">新增倍率规则</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="reload" />
    <section class="panel" v-loading="loading">
      <el-tabs v-model="tab"><el-tab-pane name="prices" label="基础售价" /><el-tab-pane name="rules" label="时段倍率" /></el-tabs>
      <div class="toolbar"><el-input v-model="query" clearable placeholder="搜索平台模型或规则" /><span class="muted">{{ tab === 'prices' ? '修改后统一保存；售价不得低于最高进货价。' : '全部时段及生效起止时间使用 UTC；结束早于开始表示跨零点。' }}</span></div>
      <el-table v-if="tab === 'prices'" :data="visiblePrices" row-key="model" stripe empty-text="请先前往平台模型新增模型">
        <el-table-column prop="model" label="平台模型" min-width="210" />
        <el-table-column label="输入售价" min-width="195"><template #default="{ row }"><el-input-number v-model="row.input_sale" class="number-editor" :precision="6" :min="0" :step="0.1" :disabled="savingPrices" controls-position="right" /></template></el-table-column>
        <el-table-column label="输出售价" min-width="195"><template #default="{ row }"><el-input-number v-model="row.output_sale" class="number-editor" :precision="6" :min="0" :step="0.1" :disabled="savingPrices" controls-position="right" /></template></el-table-column>
        <el-table-column label="最高进货价 · 输入/输出" min-width="240" align="right"><template #default="{ row }"><span class="money">{{ formatMoney(row.input_cost) }} / {{ formatMoney(row.output_cost) }}</span></template></el-table-column>
        <el-table-column label="状态" width="100"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
      </el-table>
      <el-table v-else :data="visibleRules" row-key="id" stripe empty-text="暂无倍率规则，未配置时按基础价格计费">
        <el-table-column label="平台模型 / 规则" min-width="190"><template #default="{ row }"><div>{{ row.model_name }}</div><span class="muted">{{ row.label || '未命名规则' }}</span></template></el-table-column>
        <el-table-column label="时段 · UTC" min-width="150"><template #default="{ row }">{{ row.start_time }} → {{ row.end_time }}<div v-if="row.end_time < row.start_time" class="muted">跨零点</div></template></el-table-column>
        <el-table-column label="星期" min-width="200"><template #default="{ row }">{{ row.weekdays.length ? row.weekdays.map((day: number) => weekdays[day - 1]).join('、') : '每天' }}</template></el-table-column>
        <el-table-column label="销售 / 成本倍率" min-width="150"><template #default="{ row }">{{ row.sale_multiplier }}× / {{ row.cost_multiplier }}×</template></el-table-column>
        <el-table-column label="状态" width="100"><template #default="{ row }"><el-tag :type="row.status === 'on' ? 'success' : 'info'">{{ row.status === 'on' ? '已启用' : '已停用' }}</el-tag></template></el-table-column>
        <el-table-column label="操作" width="185" fixed="right"><template #default="{ row }"><el-button type="primary" link :disabled="acting" @click="edit(row)">编辑</el-button><el-button type="warning" link :disabled="acting" @click="changeRule(row)">{{ row.status === 'on' ? '停用' : '启用' }}</el-button><el-button type="danger" link :disabled="acting" @click="changeRule(row, true)">删除</el-button></template></el-table-column>
      </el-table>
    </section>
    <el-dialog v-model="dialog" :title="editing ? '编辑倍率规则' : '新增倍率规则'" width="680px" :close-on-click-modal="false" :close-on-press-escape="!savingRule" :show-close="!savingRule" :before-close="guardDialog">
      <el-alert v-if="formError" :title="formError" type="error" :closable="false" show-icon class="form-message" />
      <el-form ref="form" :model="values" :rules="validation" label-position="top" :disabled="savingRule" @submit.prevent="saveRule">
        <div class="form-section-title">基本信息</div>
        <div class="detail-grid"><el-form-item label="平台模型" prop="model_name"><el-select v-model="values.model_name" filterable><el-option v-for="model in prices" :key="model.model" :value="model.model" :label="model.model" /></el-select></el-form-item><el-form-item label="规则名称"><el-input v-model="values.label" placeholder="如晚间高峰" /></el-form-item></div>
        <div class="form-section-title">时段与星期</div>
        <div class="detail-grid"><el-form-item label="开始时间（UTC）" prop="start_time"><el-time-picker v-model="values.start_time" format="HH:mm" value-format="HH:mm" placeholder="选择开始时间" style="width: 100%" /></el-form-item><el-form-item label="结束时间（UTC）" prop="end_time"><el-time-picker v-model="values.end_time" format="HH:mm" value-format="HH:mm" placeholder="选择结束时间" style="width: 100%" /></el-form-item></div>
        <el-form-item label="适用星期（不选表示每天）"><el-checkbox-group v-model="values.weekdays"><el-checkbox v-for="(label, index) in weekdays" :key="label" :value="index + 1">{{ label }}</el-checkbox></el-checkbox-group></el-form-item>
        <div class="form-section-title">倍率与生效范围</div>
        <div class="detail-grid"><el-form-item label="销售倍率" prop="sale_multiplier"><el-input-number v-model="values.sale_multiplier" :min="1" :precision="2" :step="0.1" /></el-form-item><el-form-item label="成本倍率" prop="cost_multiplier"><el-input-number v-model="values.cost_multiplier" :min="1" :precision="2" :step="0.1" /></el-form-item></div>
        <div class="detail-grid"><el-form-item label="生效起点（UTC，可选）"><el-date-picker v-model="values.effective_from" type="datetime" value-format="YYYY-MM-DDTHH:mm" placeholder="留空表示不限制" style="width: 100%" /></el-form-item><el-form-item label="生效终点（UTC，可选）"><el-date-picker v-model="values.effective_to" type="datetime" value-format="YYYY-MM-DDTHH:mm" placeholder="留空表示不限制" style="width: 100%" /></el-form-item></div>
        <el-form-item label="启用状态"><el-radio-group v-model="values.status"><el-radio value="on">启用</el-radio><el-radio value="off">停用</el-radio></el-radio-group></el-form-item>
        <el-alert title="服务端会检查规则时段重叠及倍率后的售价下限。" type="info" :closable="false" show-icon />
      </el-form>
      <template #footer><el-button :disabled="savingRule" @click="dialog = false">取消</el-button><el-button type="primary" :loading="savingRule" @click="saveRule">保存规则</el-button></template>
    </el-dialog>
  </div>
</template>
<style scoped>
.form-message { margin-bottom: 20px; }
</style>
