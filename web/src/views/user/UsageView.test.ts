import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UsageView from './UsageView.vue'

const mocks = vi.hoisted(() => ({
  usage: vi.fn(),
  keys: vi.fn(),
  requests: vi.fn(),
  exportData: vi.fn(),
  downloadBlob: vi.fn(),
}))

vi.mock('@/api/user', () => ({ userApi: mocks }))
vi.mock('@/utils/format', async importOriginal => ({
  ...await importOriginal<typeof import('@/utils/format')>(),
  downloadBlob: mocks.downloadBlob,
}))

const ButtonStub = {
  emits: ['click'],
  template: '<button type="button" @click="$emit(\'click\')"><slot /></button>',
}
const SelectStub = {
  props: { modelValue: String, model: String },
  emits: ['update:modelValue', 'change'],
  template: '<select :value="modelValue ?? model" @change="$emit(\'update:modelValue\', $event.target.value); $emit(\'change\', $event.target.value)"><slot /></select>',
}
const OptionStub = {
  props: { label: String, value: [String, Number] },
  template: '<option :value="value">{{ label }}</option>',
}

function mountUsage() {
  return mount(UsageView, {
    global: {
      stubs: {
        'el-button': ButtonStub,
        'el-select': SelectStub,
        'el-option': OptionStub,
        'el-radio-group': true,
        'el-radio-button': true,
        'el-input': true,
        'el-table': true,
        'el-table-column': true,
        'el-pagination': true,
        'el-empty': true,
        'el-icon': true,
        'el-tag': true,
        RouterLink: true,
      },
      directives: { loading: {} },
    },
  })
}

const emptyPage = { items: [], total: 0, page: 1, page_size: 20 }

beforeEach(() => {
  vi.clearAllMocks()
  mocks.usage.mockResolvedValue(emptyPage)
  mocks.keys.mockResolvedValue(emptyPage)
  mocks.requests.mockResolvedValue(emptyPage)
  mocks.exportData.mockResolvedValue(new Blob(['date,cost\n'], { type: 'text/csv' }))
})

describe('UsageView CSV export', () => {
  it('requests the selected range summary and downloads only the usage export blob', async () => {
    const wrapper = mountUsage()
    await flushPromises()

    await wrapper.find('select').setValue('30d')
    await flushPromises()
    const exportButton = wrapper.findAll('button').find(button => button.text().includes('导出按日汇总 CSV'))
    expect(exportButton).toBeDefined()
    await exportButton!.trigger('click')
    await flushPromises()

    expect(mocks.exportData).toHaveBeenCalledWith('usage', '30d')
    expect(mocks.downloadBlob).toHaveBeenCalledWith(expect.any(Blob), 'usage-daily-30d.csv')
    wrapper.unmount()
  })

  it('keeps the API error visible and does not attempt a download when export fails', async () => {
    mocks.exportData.mockRejectedValueOnce(new Error('导出失败'))
    const wrapper = mountUsage()
    await flushPromises()
    const exportButton = wrapper.findAll('button').find(button => button.text().includes('导出按日汇总 CSV'))
    await exportButton!.trigger('click')
    await flushPromises()

    expect(mocks.exportData).toHaveBeenCalledWith('usage', '7d')
    expect(mocks.downloadBlob).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
