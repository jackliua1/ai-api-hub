import { computed, defineComponent, inject, provide, type Ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ElMessage, ElMessageBox } from 'element-plus'
import AlertsView from './AlertsView.vue'
import { insightsApi, type AlertRow } from '@/api/insights'
import { ApiError } from '@/api/http'

vi.mock('@/api/insights', () => ({ insightsApi: { alerts: vi.fn(), resolveAlert: vi.fn() } }))
vi.mock('element-plus', async importOriginal => {
  const original = await importOriginal<typeof import('element-plus')>()
  return {
    ...original,
    ElMessage: { success: vi.fn(), error: vi.fn(), warning: vi.fn(), info: vi.fn() },
    ElMessageBox: { confirm: vi.fn().mockResolvedValue(true) },
  }
})

const SlotStub = { template: '<div><slot /></div>' }
const TableStub = defineComponent({
  props: ['data'],
  setup(props) { provide('testRows', computed(() => props.data)); return {} },
  template: '<div><slot /></div>',
})
const ColumnStub = defineComponent({
  props: ['prop'],
  setup() { return { rows: inject<Ref<AlertRow[]>>('testRows') } },
  template: '<div><template v-for="row in rows" :key="row.id"><slot :row="row">{{ prop ? row[prop] : \'\' }}</slot></template></div>',
})
const alerts: AlertRow[] = [
  { id: 1, level: 'critical', source_type: 'channel', source_id: 3, message: '渠道连续失败已触发熔断', status: 'open', last_seen_at: '2026-12-08T12:00:00Z', created_at: '2026-12-01T08:00:00Z', resolved_at: null },
  { id: 2, level: 'info', source_type: 'system', source_id: null, message: '定时任务已恢复运行', status: 'resolved', last_seen_at: '2026-12-07T09:00:00Z', created_at: '2026-11-20T08:00:00Z', resolved_at: '2026-12-08T10:00:00Z' },
]
function mountView() {
  return mount(AlertsView, {
    global: { directives: { loading: () => {} }, stubs: {
      'el-form': SlotStub, 'el-form-item': SlotStub,
      'el-button': { props: ['disabled', 'loading'], emits: ['click'], template: '<button :disabled="disabled || loading" @click="$emit(\'click\')"><slot /></button>' },
      'el-select': { props: ['modelValue'], emits: ['update:modelValue', 'change'], template: '<select :value="modelValue" @change="$emit(\'update:modelValue\', $event.target.value); $emit(\'change\', $event.target.value)"><slot /></select>' },
      'el-option': { props: ['label', 'value'], template: '<option :value="value">{{ label }}</option>' },
      'el-table': TableStub, 'el-table-column': ColumnStub, 'el-tag': SlotStub, 'el-pagination': SlotStub, 'el-icon': SlotStub,
    } },
  })
}

beforeEach(() => {
  vi.mocked(insightsApi.alerts).mockResolvedValue({ items: alerts, total: 42, page: 1, page_size: 20 })
})

describe('AlertsView', () => {
  it('loads open alerts on the first page by default and renders level tags, sources and resolved placeholders', async () => {
    const wrapper = mountView()
    await flushPromises()
    expect(insightsApi.alerts).toHaveBeenCalledWith({ q: '', status: 'open', level: '', page: 1, page_size: 20 })
    expect(wrapper.text()).toContain('严重')
    expect(wrapper.text()).toContain('提示')
    expect(wrapper.text()).toContain('未关闭')
    expect(wrapper.text()).toContain('已关闭')
    expect(wrapper.text()).toContain('渠道连续失败已触发熔断')
    expect(wrapper.text()).toContain('channel #3')
    expect(wrapper.text()).toContain('system')
    wrapper.unmount()
  })

  it('reloads page 1 when the status or level filter changes', async () => {
    const wrapper = mountView()
    await flushPromises()
    const selects = wrapper.findAll('select')
    await selects[0]!.setValue('resolved')
    await flushPromises()
    expect(insightsApi.alerts).toHaveBeenLastCalledWith({ q: '', status: 'resolved', level: '', page: 1, page_size: 20 })
    await selects[1]!.setValue('critical')
    await flushPromises()
    expect(insightsApi.alerts).toHaveBeenLastCalledWith({ q: '', status: 'resolved', level: 'critical', page: 1, page_size: 20 })
    wrapper.unmount()
  })

  it('sends the whitelisted sort columns through the server sort params', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.onSortChange({ prop: 'level', order: 'descending' })
    await flushPromises()
    expect(insightsApi.alerts).toHaveBeenLastCalledWith({ q: '', status: 'open', level: '', sort: 'level', order: 'desc', page: 1, page_size: 20 })
    vm.onSortChange({ prop: 'resolved_at', order: 'ascending' })
    await flushPromises()
    expect(insightsApi.alerts).toHaveBeenLastCalledWith({ q: '', status: 'open', level: '', sort: 'resolved_at', order: 'asc', page: 1, page_size: 20 })
    vm.onSortChange({ prop: 'resolved_at', order: null })
    await flushPromises()
    expect(insightsApi.alerts).toHaveBeenLastCalledWith({ q: '', status: 'open', level: '', page: 1, page_size: 20 })
    wrapper.unmount()
  })

  it('keeps the error state available for retry and paginates with the requested page', async () => {
    vi.mocked(insightsApi.alerts).mockRejectedValueOnce(new Error('告警服务不可用'))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain('告警服务不可用')
    await wrapper.findAll('button').find(button => button.text() === '重新加载')!.trigger('click')
    await flushPromises()
    expect(insightsApi.alerts).toHaveBeenCalledTimes(2)
    const vm = wrapper.vm as any
    vm.page = 2
    await vm.load()
    expect(insightsApi.alerts).toHaveBeenLastCalledWith({ q: '', status: 'open', level: '', page: 2, page_size: 20 })
    wrapper.unmount()
  })

  it('marks an open alert resolved after confirmation and refreshes the list', async () => {
    vi.mocked(insightsApi.resolveAlert).mockResolvedValue(null)
    const wrapper = mountView()
    await flushPromises()
    // 仅 open 行展示“标记解决”，已解决行（id 2）不再出现该操作。
    const resolveButtons = wrapper.findAll('button').filter(button => button.text() === '标记解决')
    expect(resolveButtons).toHaveLength(1)
    await resolveButtons[0]!.trigger('click')
    await flushPromises()
    expect(ElMessageBox.confirm).toHaveBeenCalledWith('确认将告警 #1 标记为已解决？', '确认标记解决', { confirmButtonText: '标记解决', cancelButtonText: '取消' })
    expect(insightsApi.resolveAlert).toHaveBeenCalledWith(1)
    expect(ElMessage.success).toHaveBeenCalledWith('告警已标记解决')
    expect(insightsApi.alerts).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('does not call resolve when the confirmation dialog is cancelled', async () => {
    vi.mocked(ElMessageBox.confirm).mockRejectedValueOnce(new Error('cancel'))
    const wrapper = mountView()
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '标记解决')!.trigger('click')
    await flushPromises()
    expect(insightsApi.resolveAlert).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(insightsApi.alerts).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('reports a missing alert and refreshes when resolve returns 404', async () => {
    vi.mocked(insightsApi.resolveAlert).mockRejectedValueOnce(new ApiError('资源不存在', 40400, 404))
    const wrapper = mountView()
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '标记解决')!.trigger('click')
    await flushPromises()
    expect(insightsApi.resolveAlert).toHaveBeenCalledWith(1)
    expect(ElMessage.info).toHaveBeenCalledWith('告警已不存在')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(insightsApi.alerts).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })
})
