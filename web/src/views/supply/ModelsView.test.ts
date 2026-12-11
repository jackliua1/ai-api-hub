import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ModelsView from './ModelsView.vue'
import { supplyApi, type Channel, type ChannelModel, type Provider } from '@/api/supply'

vi.mock('@/api/supply', () => ({
  supplyApi: {
    models: vi.fn(),
    channels: vi.fn(),
    providers: vi.fn(),
    createModel: vi.fn(),
    updateModel: vi.fn(),
    deleteModel: vi.fn(),
    mappings: vi.fn(),
    createMapping: vi.fn(),
    updateMapping: vi.fn(),
    deleteMapping: vi.fn(),
  },
}))

vi.mock('element-plus', async importOriginal => {
  const original = await importOriginal<typeof import('element-plus')>()
  return {
    ...original,
    ElMessage: { success: vi.fn(), error: vi.fn(), warning: vi.fn() },
    ElMessageBox: { confirm: vi.fn().mockResolvedValue(true) },
  }
})

const channels: Channel[] = [1, 2].map(id => ({
  id, name: `channel-${id}`, provider_id: id, protocol: '', base_url: `https://channel-${id}.example`,
  weight: 100, priority: 1, timeout_ms: 30000, rate_limit_rpm: null,
  extra_headers: null, status: 'enabled', created_at: '', updated_at: '',
}))
const providers: Provider[] = [1, 2].map(id => ({
  id, code: `provider-${id}`, name: `provider-${id}`, adapter: 'openai', protocol: 'chat_completions', website: null,
  balance: null, status: 'active', remark: null, channel_count: 1, created_at: '', updated_at: '',
}))

const page = <T>(items: T[]) => ({ items, total: items.length, page: 1, page_size: 20 })

const ButtonStub = { props: ['disabled', 'loading'], emits: ['click'], template: '<button :disabled="disabled" @click="$emit(\'click\')"><slot /></button>' }
const InputStub = { props: ['modelValue'], emits: ['update:modelValue'], template: '<input :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />' }
const SelectStub = { props: ['modelValue', 'multiple', 'disabled'], emits: ['update:modelValue'], template: '<select :aria-label="$attrs[\'aria-label\']" :multiple="multiple" :disabled="disabled" @change="multiple ? $emit(\'update:modelValue\', Array.from($event.target.selectedOptions, option => Number(option.value))) : $emit(\'update:modelValue\', $event.target.value)"><slot /></select>' }
const OptionStub = { props: ['label', 'value'], template: '<option :value="value">{{ label }}</option>' }
const FormItemStub = { props: ['label'], template: '<label><span>{{ label }}</span><slot /></label>' }
const FormStub = { props: ['model', 'rules', 'disabled'], template: '<form><slot /></form>', methods: { validate: async () => true, clearValidate: () => undefined } }
const DialogStub = { props: ['modelValue'], template: '<div v-if="modelValue"><slot /><slot name="footer" /></div>' }
const NoopStub = { template: '<div><slot /></div>' }
const TableStub = { template: '<div />' }

function mountView() {
  return mount(ModelsView, {
    global: {
      directives: { loading: () => undefined },
      stubs: {
        'el-button': ButtonStub,
        'el-input': InputStub,
        'el-input-number': InputStub,
        'el-select': SelectStub,
        'el-option': OptionStub,
        'el-form': FormStub,
        'el-form-item': FormItemStub,
        'el-radio-group': NoopStub,
        'el-radio': NoopStub,
        'el-switch': NoopStub,
        'el-alert': NoopStub,
        'el-dialog': DialogStub,
        'el-table': TableStub,
        'el-table-column': NoopStub,
        'el-pagination': NoopStub,
        'el-empty': NoopStub,
        'el-tag': NoopStub,
        'page-header': NoopStub,
        'PageHeader': NoopStub,
        'ErrorState': NoopStub,
        'StatusTag': NoopStub,
      },
    },
  })
}

async function chooseChannels(wrapper: ReturnType<typeof mountView>, ids: number[]) {
  const selector = wrapper.findAllComponents(SelectStub).find(component => component.attributes('aria-label') === '选择渠道')
  if (!selector) throw new Error('channel selector was not rendered')
  selector.vm.$emit('update:modelValue', ids)
  await flushPromises()
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(supplyApi.models).mockResolvedValue(page([]))
  vi.mocked(supplyApi.channels).mockResolvedValue(page(channels))
  vi.mocked(supplyApi.providers).mockResolvedValue(page(providers))
  vi.mocked(supplyApi.mappings).mockResolvedValue(page([] as ChannelModel[]))
  vi.mocked(supplyApi.createModel).mockResolvedValue({ model: 'new-model', input_sale: 1, output_sale: 2, status: 'off' })
  vi.mocked(supplyApi.updateModel).mockResolvedValue({ model: 'new-model', input_sale: 1, output_sale: 2, status: 'off' })
  vi.mocked(supplyApi.createMapping).mockResolvedValue({ id: 101 })
})

describe('ModelsView model binding workflow', () => {
  it('shows the channel selector immediately and creates detail rows from the selection', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.edit()
    const selector = wrapper.find('select[aria-label="选择渠道"]')
    expect(selector.exists()).toBe(true)
    expect(selector.text()).toContain('channel-1 · provider-1（渠道启用，供应商正常）')
    await chooseChannels(wrapper, [1, 2])

    expect(vm.bindingDrafts.map((row: { channel_id: number }) => row.channel_id)).toEqual([1, 2])
    expect(wrapper.findAll('.binding-row')).toHaveLength(2)
  })

  it('updates default aliases after choosing channels first and stops following after manual input', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.edit()
    await chooseChannels(wrapper, [1, 2])
    expect(vm.bindingDrafts.map((row: { upstream_model: string }) => row.upstream_model)).toEqual(['', ''])

    vm.values.model = 'first-model'
    await flushPromises()
    const firstAlias = wrapper.findAll('.binding-row')[0]!.find('input')
    // Editing to the current default still makes this an explicit user choice.
    await firstAlias.setValue('first-model')
    vm.values.model = 'renamed-model'
    await flushPromises()

    expect(vm.bindingDrafts.map((row: { upstream_model: string }) => row.upstream_model)).toEqual(['first-model', 'renamed-model'])
    await firstAlias.setValue('vendor-specific-alias')
    vm.values.model = 'final-model'
    await flushPromises()
    expect(vm.bindingDrafts.map((row: { upstream_model: string }) => row.upstream_model)).toEqual(['vendor-specific-alias', 'final-model'])
  })

  it('preserves channel detail edits when a selection is removed and re-added', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.edit()
    const selector = wrapper.find('select[aria-label="选择渠道"]')
    await chooseChannels(wrapper, [1])
    const original = vm.bindingDrafts[0]
    Object.assign(original, { upstream_model: 'custom-alias', input_cost: 0.123456, output_cost: 0.654321, enabled: false })
    const originalKey = original.key

    await chooseChannels(wrapper, [])
    await chooseChannels(wrapper, [1])

    expect(vm.bindingDrafts[0]).toBe(original)
    expect(vm.bindingDrafts[0]).toMatchObject({
      key: originalKey, upstream_model: 'custom-alias', input_cost: 0.123456,
      output_cost: 0.654321, enabled: false,
    })
  })

  it('loads selected mapping IDs and preserves persisted details while changing the selection', async () => {
    const persisted: ChannelModel = {
      id: 21, channel_id: 1, platform_model: 'existing-model', upstream_model: 'existing-alias',
      input_cost: 0.123456, output_cost: 0.654321, enabled: false,
    }
    vi.mocked(supplyApi.mappings).mockImplementation(async channelId => page(channelId === 1 ? [persisted] : []))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.edit({
      model: 'existing-model', input_sale: 3, output_sale: 4, input_cost: 0.123456,
      output_cost: 0.654321, description: null, status: 'off', updated_at: '',
    })
    const original = vm.bindingDrafts[0]
    expect(vm.selectedChannelIds).toEqual([1])
    const selector = wrapper.find('select[aria-label="选择渠道"]')
    await chooseChannels(wrapper, [1, 2])
    await chooseChannels(wrapper, [2])
    await chooseChannels(wrapper, [1, 2])

    expect(vm.bindingDrafts[0]).toBe(original)
    expect(vm.bindingDrafts[0]).toMatchObject({
      id: 21, key: 'mapping:21', upstream_model: 'existing-alias',
      input_cost: 0.123456, output_cost: 0.654321, enabled: false,
    })
    await vm.save()
    expect(supplyApi.createModel).not.toHaveBeenCalled()
    expect(supplyApi.createMapping).toHaveBeenCalledTimes(1)
    expect(supplyApi.createMapping).toHaveBeenCalledWith(expect.objectContaining({ channel_id: 2 }))
    expect(supplyApi.updateMapping).not.toHaveBeenCalled()
    expect(supplyApi.deleteMapping).not.toHaveBeenCalled()
  })

  it('creates a down draft, saves a real binding, then applies the requested status', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.edit()
    await chooseChannels(wrapper, [1])
    vm.values.model = 'new-model'
    vm.values.input_sale = 3
    vm.values.output_sale = 4
    vm.values.status = 'on'
    Object.assign(vm.bindingDrafts[0], { upstream_model: 'vendor-alias', input_cost: 0, output_cost: 0.000001 })

    await vm.save()
    await flushPromises()

    expect(supplyApi.createModel).toHaveBeenCalledWith(expect.objectContaining({ model: 'new-model', status: 'off' }))
    expect(supplyApi.createMapping).toHaveBeenCalledWith({
      channel_id: 1, platform_model: 'new-model', upstream_model: 'vendor-alias',
      input_cost: 0, output_cost: 0.000001, enabled: true,
    })
    expect(supplyApi.updateModel).toHaveBeenLastCalledWith('new-model', expect.objectContaining({ input_sale: 3, output_sale: 4, status: 'on' }))
  })

  it('restores channel selection after a failed refresh without discarding the new model draft', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.edit()
    await chooseChannels(wrapper, [1])
    vm.values.model = 'draft-model'
    Object.assign(vm.bindingDrafts[0], { upstream_model: 'custom-alias', input_cost: 0.123456 })

    vi.mocked(supplyApi.channels).mockRejectedValueOnce(new Error('channels unavailable'))
    expect(await vm.refreshSupply()).toBe(false)
    expect(wrapper.find('select[aria-label="选择渠道"]').attributes('disabled')).toBeDefined()

    await vm.retryBindings()
    await chooseChannels(wrapper, [1, 2])

    expect(wrapper.find('select[aria-label="选择渠道"]').attributes('disabled')).toBeUndefined()
    expect(vm.bindingDrafts.map((row: { channel_id: number }) => row.channel_id)).toEqual([1, 2])
    expect(vm.bindingDrafts[0]).toMatchObject({ upstream_model: 'custom-alias', input_cost: 0.123456 })
  })

  it('does not create the model when publishing without an enabled binding', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.edit()
    vm.values.model = 'unbound-model'
    vm.values.status = 'on'

    await vm.save()

    expect(supplyApi.createModel).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('渠道绑定')
  })

  it('allows a no-channel model to remain an explicit off draft', async () => {
    vi.mocked(supplyApi.channels).mockResolvedValue(page([]))
    vi.mocked(supplyApi.mappings).mockResolvedValue(page([]))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.edit()
    vm.values.model = 'draft-model'
    vm.values.status = 'off'

    await vm.save()

    expect(supplyApi.createModel).toHaveBeenCalledWith(expect.objectContaining({ model: 'draft-model', status: 'off' }))
    expect(supplyApi.createMapping).not.toHaveBeenCalled()
  })

  it('keeps the model draft and retries only the failed mapping without creating a duplicate model', async () => {
    vi.mocked(supplyApi.createMapping)
      .mockResolvedValueOnce({ id: 101 })
      .mockRejectedValueOnce(new Error('mapping unavailable'))
      .mockResolvedValueOnce({ id: 102 })
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.edit()
    await chooseChannels(wrapper, [1, 2])
    vm.values.model = 'retry-model'
    vm.values.status = 'off'
    vm.bindingDrafts[0].upstream_model = 'retry-alias'

    await vm.save()
    expect(supplyApi.createModel).toHaveBeenCalledTimes(1)
    expect(supplyApi.createMapping).toHaveBeenCalledTimes(2)
    expect(vm.dialog).toBe(true)
    expect(vm.bindingDrafts).toHaveLength(2)
    expect(vm.bindingDrafts[0]).toMatchObject({ id: 101, upstream_model: 'retry-alias' })

    await vm.save()
    await flushPromises()
    expect(supplyApi.createModel).toHaveBeenCalledTimes(1)
    expect(supplyApi.createMapping).toHaveBeenCalledTimes(3)
    expect(vi.mocked(supplyApi.createMapping).mock.calls.map(([input]) => input.channel_id)).toEqual([1, 2, 2])
    expect(supplyApi.updateMapping).not.toHaveBeenCalled()
  })

  it('resets to the first page when the page size changes', async () => {
    const manyModels = Array.from({ length: 25 }, (_, index) => ({
      model: `model-${index}`, input_sale: 1, output_sale: 2, input_cost: 0.5, output_cost: 0.6,
      description: null, status: 'on' as const, updated_at: '',
    }))
    vi.mocked(supplyApi.models).mockResolvedValue(page(manyModels))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.page = 2
    await flushPromises()
    expect(vm.page).toBe(2)

    await vm.onSizeChange()

    expect(vm.page).toBe(1)
  })
})
