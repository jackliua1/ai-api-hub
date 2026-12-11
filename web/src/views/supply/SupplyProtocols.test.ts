import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { computed, defineComponent, inject, provide, type Component, type ComputedRef } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ElMessage } from 'element-plus'
import { api } from '@/api/http'
import type { Channel, Provider } from '@/api/supply'
import ProvidersView from './ProvidersView.vue'
import ChannelsView from './ChannelsView.vue'

vi.mock('@/api/http', () => ({
  api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() },
}))

vi.mock('element-plus', async importOriginal => {
  const original = await importOriginal<typeof import('element-plus')>()
  return {
    ...original,
    ElMessage: { success: vi.fn(), error: vi.fn(), warning: vi.fn() },
    ElMessageBox: { confirm: vi.fn() },
  }
})

const protocols = [
  { value: 'chat_completions', label: 'Chat Completions' },
  { value: 'anthropic_messages', label: 'Anthropic Messages' },
  { value: 'responses', label: 'Responses' },
] as const

function provider(id = 1, protocol = 'anthropic_messages'): Provider {
  return {
    id, code: `provider-${id}`, name: `provider-${id}`, adapter: 'openaicompat', protocol,
    website: null, balance: null, status: 'active', remark: null, channel_count: 1,
    created_at: '', updated_at: '',
  }
}
function channel(id = 1, protocol = ''): Channel {
  return {
    id, name: `channel-${id}`, provider_id: 1, protocol, base_url: 'https://upstream.example/v1',
    weight: 100, priority: 100, timeout_ms: 30000, rate_limit_rpm: null,
    extra_headers: null, status: 'enabled', created_at: '', updated_at: '',
  }
}
function withoutProtocol<T extends { protocol: string }>(row: T): T {
  const legacy = { ...row }
  Reflect.deleteProperty(legacy, 'protocol')
  return legacy
}
const page = <T>(items: T[]) => ({ items, total: items.length, page: 1, page_size: 20 })
let providerRows: Provider[]
let channelRows: Channel[]

const ButtonStub = { props: ['disabled', 'loading'], emits: ['click'], template: '<button type="button" :disabled="disabled || loading" @click="$emit(\'click\')"><slot /></button>' }
const InputStub = { props: ['modelValue'], emits: ['update:modelValue'], template: '<input :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />' }
const SelectStub = { props: ['modelValue', 'disabled'], emits: ['update:modelValue'], template: '<select :value="modelValue" :disabled="disabled" @change="$emit(\'update:modelValue\', typeof modelValue === \'number\' ? Number($event.target.value) : $event.target.value)"><slot /></select>' }
const OptionStub = { props: ['label', 'value'], template: '<option :value="value">{{ label }}</option>' }
const FormItemStub = { props: ['label'], template: '<label><span>{{ label }}</span><slot /></label>' }
const FormStub = { props: ['model', 'rules'], template: '<form><slot /></form>', methods: { validate: async () => true } }
const DialogStub = { props: ['modelValue'], template: '<div v-if="modelValue"><slot /><slot name="footer" /></div>' }
const NoopStub = { template: '<div><slot /></div>' }
const TableStub = defineComponent({
  props: ['data'],
  setup(props) {
    provide('protocol-test-rows', computed(() => props.data as Record<string, unknown>[]))
  },
  template: '<div><slot /></div>',
})
const ColumnStub = defineComponent({
  props: ['label', 'prop'],
  setup() {
    return { rows: inject<ComputedRef<Record<string, unknown>[]>>('protocol-test-rows') }
  },
  template: '<section :data-column="label"><div v-for="(row, index) in rows" :key="index" class="table-cell"><slot :row="row">{{ prop ? row[prop] : \'\' }}</slot></div></section>',
})
const wrappers: VueWrapper[] = []

async function mountView(component: Component) {
  const wrapper = mount(component, {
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
        'el-dialog': DialogStub,
        'el-table': TableStub,
        'el-table-column': ColumnStub,
        'el-empty': NoopStub,
        'el-tag': NoopStub,
        'el-switch': NoopStub,
      },
    },
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
async function clickButton(wrapper: VueWrapper, text: string) {
  const button = wrapper.findAll('button').find(item => item.text() === text)
  if (!button) throw new Error(`Button not rendered: ${text}`)
  await button.trigger('click')
  await flushPromises()
}
function field(wrapper: VueWrapper, label: string) {
  const item = wrapper.findAll('form label').find(item => item.find('span').text() === label)
  if (!item) throw new Error(`Form field not rendered: ${label}`)
  return item
}
function protocolSelect(wrapper: VueWrapper) {
  return wrapper.get<HTMLSelectElement>('form select[aria-label]')
}
async function fillChannel(wrapper: VueWrapper) {
  await field(wrapper, '渠道名称').get('input').setValue('new-channel')
  await field(wrapper, '所属供应商').get('select').setValue('1')
  await field(wrapper, 'Base URL').get('input').setValue('https://upstream.example/proxy/v1')
  await field(wrapper, 'API Key').get('input').setValue('test-key')
}
function mockReads() {
  vi.mocked(api.get).mockImplementation(async url => {
    if (url === '/api/admin/providers') return page(providerRows)
    if (url === '/api/admin/channels') return page(channelRows)
    if (url === '/api/admin/models') return page([])
    // 编辑弹窗先回读详情（GET /providers/:id、/channels/:id）。
    const providerDetail = /^\/api\/admin\/providers\/(\d+)$/.exec(String(url))
    if (providerDetail) return providerRows.find(row => row.id === Number(providerDetail[1])) ?? null
    const channelDetail = /^\/api\/admin\/channels\/(\d+)$/.exec(String(url))
    if (channelDetail) return channelRows.find(row => row.id === Number(channelDetail[1])) ?? null
    throw new Error(`Unexpected read: ${url}`)
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  providerRows = [provider(), provider(2, 'responses')]
  channelRows = [channel(), channel(2, 'chat_completions')]
  mockReads()
  vi.mocked(api.post).mockResolvedValue(null)
  vi.mocked(api.put).mockResolvedValue(null)
})
afterEach(() => {
  wrappers.forEach(wrapper => wrapper.unmount())
  wrappers.length = 0
})

describe('provider upstream protocols', () => {
  it.each(protocols)('creates a provider using $label while keeping the adapter field', async ({ value }) => {
    const wrapper = await mountView(ProvidersView)
    await clickButton(wrapper, '新增供应商')
    const select = protocolSelect(wrapper)
    expect(select.element.value).toBe('chat_completions')
    expect(select.findAll('option').map(option => [option.attributes('value'), option.text()]))
      .toEqual(protocols.map(option => [option.value, option.label]))
    await field(wrapper, '供应商 code').get('input').setValue('new-provider')
    await field(wrapper, '名称').get('input').setValue('New provider')
    await field(wrapper, '适配器').get('input').setValue('custom-adapter')
    await select.setValue(value)
    await clickButton(wrapper, '保存')

    expect(api.post).toHaveBeenCalledWith('/api/admin/providers', {
      code: 'new-provider', name: 'New provider', adapter: 'custom-adapter', protocol: value,
      website: null, status: 'active', remark: null,
    })
  })

  it.each([
    ...protocols,
    { value: undefined, label: 'Chat Completions' },
  ])('shows and preserves the default protocol when editing $value', async ({ value, label }) => {
    const row = value === undefined ? withoutProtocol(provider()) : provider(1, value)
    row.adapter = 'existing-adapter'
    providerRows = [row]
    const wrapper = await mountView(ProvidersView)
    expect(wrapper.get('[data-column="默认接口协议"]').text()).toBe(label)
    expect(wrapper.get('[data-column="适配器"]').text()).toBe('existing-adapter')
    await clickButton(wrapper, '编辑')
    expect(protocolSelect(wrapper).element.value).toBe(value ?? 'chat_completions')
    await clickButton(wrapper, '保存')

    expect(api.put).toHaveBeenCalledWith('/api/admin/providers/1', expect.objectContaining({
      adapter: 'existing-adapter', protocol: value ?? 'chat_completions',
    }))
    expect(api.post).not.toHaveBeenCalled()
  })
})

describe('channel upstream protocols', () => {
  it('shows each effective protocol and whether it is inherited or explicitly selected', async () => {
    const wrapper = await mountView(ChannelsView)
    const cells = wrapper.get('[data-column="有效接口协议"]').findAll('.table-cell')
    expect(cells[0]!.text()).toContain('Anthropic Messages')
    expect(cells[0]!.text()).toContain('继承供应商默认')
    expect(cells[1]!.text()).toContain('Chat Completions')
    expect(cells[1]!.text()).toContain('渠道单独指定')
  })

  it('updates the provider default hint and sends an empty protocol when creating an inherited channel', async () => {
    const wrapper = await mountView(ChannelsView)
    await clickButton(wrapper, '新增渠道')
    const select = protocolSelect(wrapper)
    expect(select.element.value).toBe('')
    expect(select.findAll('option').map(option => [option.attributes('value'), option.text()]))
      .toEqual([['', '继承供应商默认'], ...protocols.map(option => [option.value, option.label])])
    expect(wrapper.get('#channel-protocol-help').text()).toContain('选择供应商后')
    await fillChannel(wrapper)
    expect(wrapper.get('#channel-protocol-help').text()).toContain('当前供应商默认：Anthropic Messages')
    await field(wrapper, '所属供应商').get('select').setValue('2')
    expect(wrapper.get('#channel-protocol-help').text()).toContain('当前供应商默认：Responses')
    expect(select.element.value).toBe('')
    const baseUrlHelp = wrapper.get('#channel-base-url-help').text()
    expect(baseUrlHelp).toContain('代理路径前缀')
    expect(baseUrlHelp).toContain('/v1/chat/completions')
    expect(baseUrlHelp).toContain('/v1/messages')
    expect(baseUrlHelp).toContain('/v1/responses')
    await clickButton(wrapper, '保存')

    expect(api.post).toHaveBeenCalledWith('/api/admin/channels', {
      name: 'new-channel', provider_id: 2, protocol: '', base_url: 'https://upstream.example/proxy/v1',
      api_key: 'test-key', weight: 100, priority: 100, timeout_ms: 30000, rate_limit_rpm: null,
      extra_headers: null, status: 'enabled',
    })
  })

  it.each(protocols)('sends an explicit $label channel override', async ({ value }) => {
    const wrapper = await mountView(ChannelsView)
    await clickButton(wrapper, '新增渠道')
    await fillChannel(wrapper)
    await protocolSelect(wrapper).setValue(value)
    await clickButton(wrapper, '保存')

    expect(api.post).toHaveBeenCalledWith('/api/admin/channels', expect.objectContaining({
      provider_id: 1, protocol: value, api_key: 'test-key',
    }))
  })

  it('edits legacy data as inherited Chat Completions and leaves the existing key untouched', async () => {
    providerRows = [withoutProtocol(provider())]
    channelRows = [withoutProtocol(channel())]
    const wrapper = await mountView(ChannelsView)
    expect(wrapper.get('[data-column="有效接口协议"]').text()).toContain('Chat Completions')
    await clickButton(wrapper, '编辑')
    expect(protocolSelect(wrapper).element.value).toBe('')
    expect(wrapper.get('#channel-protocol-help').text()).toContain('当前供应商默认：Chat Completions')
    expect(field(wrapper, 'API Key').get<HTMLInputElement>('input').element.value).toBe('')
    await clickButton(wrapper, '保存')

    expect(api.put).toHaveBeenCalledWith('/api/admin/channels/1', expect.objectContaining({
      protocol: '', api_key: '', provider_id: 1,
    }))
  })

  it('clears an existing override to inheritance while preserving headers and the existing key', async () => {
    channelRows = [{ ...channel(1, 'responses'), extra_headers: { 'X-Region': 'cn' } }]
    const wrapper = await mountView(ChannelsView)
    await clickButton(wrapper, '编辑')
    expect(protocolSelect(wrapper).element.value).toBe('responses')
    await protocolSelect(wrapper).setValue('')
    await clickButton(wrapper, '保存')

    expect(api.put).toHaveBeenCalledWith('/api/admin/channels/1', expect.objectContaining({
      protocol: '', api_key: '', extra_headers: { 'X-Region': 'cn' },
    }))
    expect(api.post).not.toHaveBeenCalled()
  })

  it('keeps the selected protocol after a save fails and resets it for a new channel', async () => {
    vi.mocked(api.post).mockRejectedValueOnce(new Error('channel save failed'))
    const wrapper = await mountView(ChannelsView)
    await clickButton(wrapper, '新增渠道')
    await fillChannel(wrapper)
    await protocolSelect(wrapper).setValue('responses')
    await clickButton(wrapper, '保存')
    expect(ElMessage.error).toHaveBeenCalledWith('channel save failed')
    expect(protocolSelect(wrapper).element.value).toBe('responses')
    expect(field(wrapper, 'API Key').get<HTMLInputElement>('input').element.value).toBe('test-key')
    await clickButton(wrapper, '取消')
    await clickButton(wrapper, '新增渠道')
    expect(protocolSelect(wrapper).element.value).toBe('')
    expect(field(wrapper, 'API Key').get<HTMLInputElement>('input').element.value).toBe('')
  })

  it('does not guess an inherited protocol when providers fail to load and resolves it after retry', async () => {
    vi.mocked(api.get).mockImplementation(async url => {
      if (url === '/api/admin/providers') throw new Error('providers unavailable')
      return page(url === '/api/admin/channels' ? channelRows : [])
    })
    const wrapper = await mountView(ChannelsView)
    const column = () => wrapper.get('[data-column="有效接口协议"]').findAll('.table-cell')
    expect(column()[0]!.text()).toContain('暂无法确认')
    expect(column()[1]!.text()).toContain('Chat Completions')
    expect(wrapper.text()).toContain('providers unavailable')
    mockReads()
    await clickButton(wrapper, '重新加载')
    expect(column()[0]!.text()).toContain('Anthropic Messages')
    expect(wrapper.text()).not.toContain('providers unavailable')
  })
})
