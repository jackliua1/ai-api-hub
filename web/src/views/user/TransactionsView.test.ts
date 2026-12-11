import { computed, defineComponent, inject, provide, type Ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import TransactionsView from './TransactionsView.vue'
import { userApi } from '@/api/user'
import { downloadBlob } from '@/utils/format'
import type { UserTransaction } from '@/api/types'

vi.mock('@/api/user', () => ({ userApi: { transactions: vi.fn(), exportData: vi.fn() } }))
vi.mock('@/utils/format', async importOriginal => ({
  ...await importOriginal<typeof import('@/utils/format')>(), downloadBlob: vi.fn(),
}))

const SlotStub = { template: '<div><slot /></div>' }
const TableStub = defineComponent({
  props: ['data'], setup(props) { provide('testRows', computed(() => props.data)); return {} },
  template: '<div><slot /></div>',
})
const ColumnStub = defineComponent({
  setup() { return { rows: inject<Ref<UserTransaction[]>>('testRows') } },
  template: '<div><template v-for="row in rows" :key="row.id"><slot :row="row" /></template></div>',
})
const transactions: UserTransaction[] = [
  { id: 1, type: 'consume', amount: -0.0068, balance_after: 128.4012, remark: 'model-a', order_id: null, order_no: null, usage_log_id: 8, request_id: 'req_1234', created_at: '2026-12-08T12:00:00Z' },
  { id: 2, type: 'recharge', amount: 500, balance_after: 628.4012, remark: null, order_id: 9, order_no: '202612080009', usage_log_id: null, request_id: null, created_at: '2026-12-08T12:00:00Z' },
]
function mountView() {
  return mount(TransactionsView, {
    global: { directives: { loading: () => {} }, stubs: {
      'el-button': { props: ['disabled', 'loading'], emits: ['click'], template: '<button :disabled="disabled || loading" @click="$emit(\'click\')"><slot /></button>' },
      'el-select': { props: ['modelValue'], emits: ['update:modelValue', 'change'], template: '<select :value="modelValue" @change="$emit(\'update:modelValue\', $event.target.value); $emit(\'change\', $event.target.value)"><slot /></select>' },
      'el-option': { props: ['label', 'value'], template: '<option :value="value">{{ label }}</option>' },
      'el-table': TableStub, 'el-table-column': ColumnStub, 'el-tag': SlotStub, 'el-pagination': SlotStub, 'el-icon': SlotStub,
    } },
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(userApi.transactions).mockResolvedValue({ items: transactions, total: 42, page: 1, page_size: 20 })
  vi.mocked(userApi.exportData).mockResolvedValue(new Blob(['csv'], { type: 'text/csv' }))
})

describe('TransactionsView', () => {
  it('omits the all-types filter and displays signed six-decimal money and transaction associations', async () => {
    const wrapper = mountView()
    await flushPromises()
    expect(userApi.transactions).toHaveBeenCalledWith({ range: '7d', page: 1, page_size: 20 })
    expect(vi.mocked(userApi.transactions).mock.calls[0]![0]).not.toHaveProperty('type')
    expect(wrapper.text()).toContain('−0.006800')
    expect(wrapper.text()).toContain('+500.000000')
    expect(wrapper.text()).toContain('128.401200')
    expect(wrapper.text()).toContain('req_1234')
    expect(wrapper.text()).toContain('202612080009')
    wrapper.unmount()
  })

  it('resets pagination for type and range filters and uses the selected page', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.page = 2
    await wrapper.get('#transaction-type').setValue('consume')
    await flushPromises()
    expect(userApi.transactions).toHaveBeenLastCalledWith({ type: 'consume', range: '7d', page: 1, page_size: 20 })
    await wrapper.get('#transaction-range').setValue('30d')
    await flushPromises()
    vm.page = 2
    await vm.load()
    expect(userApi.transactions).toHaveBeenLastCalledWith({ type: 'consume', range: '30d', page: 2, page_size: 20 })
    await wrapper.get('#transaction-type').setValue('')
    await flushPromises()
    expect(userApi.transactions).toHaveBeenLastCalledWith({ range: '30d', page: 1, page_size: 20 })
    wrapper.unmount()
  })

  it('exports the selected range across all types independently of list filters and locks duplicate exports', async () => {
    let resolveExport!: (blob: Blob) => void
    vi.mocked(userApi.exportData).mockImplementationOnce(() => new Promise(resolve => { resolveExport = resolve }))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.filters.type = 'consume'
    vm.filters.range = '30d'
    vm.page = 2
    const first = vm.exportCsv()
    await vm.exportCsv()
    expect(userApi.exportData).toHaveBeenCalledTimes(1)
    expect(userApi.exportData).toHaveBeenCalledWith('transactions', '30d')
    const blob = new Blob(['csv'])
    resolveExport(blob)
    await first
    await flushPromises()
    expect(downloadBlob).toHaveBeenCalledWith(blob, 'transactions-30d.csv')
    expect(wrapper.text()).toContain('全部类型，最多最新 5000 条')
    wrapper.unmount()
  })

  it('exposes independent read and export retries after failures', async () => {
    vi.mocked(userApi.transactions).mockRejectedValueOnce(new Error('流水加载失败'))
    vi.mocked(userApi.exportData).mockRejectedValueOnce(new Error('导出不可用'))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain('流水加载失败')
    await wrapper.findAll('button').find(button => button.text() === '重新加载')!.trigger('click')
    await flushPromises()
    expect(userApi.transactions).toHaveBeenCalledTimes(2)
    await (wrapper.vm as any).exportCsv()
    await flushPromises()
    expect(wrapper.text()).toContain('导出不可用')
    await wrapper.findAll('button').find(button => button.text() === '重试导出')!.trigger('click')
    await flushPromises()
    expect(userApi.exportData).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('ignores stale list responses after filters change', async () => {
    let resolveFirst!: (value: { items: UserTransaction[]; total: number; page: number; page_size: number }) => void
    vi.mocked(userApi.transactions).mockImplementationOnce(() => new Promise(resolve => { resolveFirst = resolve }))
    const wrapper = mountView()
    const vm = wrapper.vm as any
    vm.filters.type = 'recharge'
    await vm.load()
    resolveFirst({ items: [], total: 0, page: 1, page_size: 20 })
    await flushPromises()
    expect(vm.rows).toHaveLength(2)
    expect(vm.total).toBe(42)
    wrapper.unmount()
  })
})
