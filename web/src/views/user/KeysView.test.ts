import { computed, defineComponent, inject, provide, type Ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import KeysView from './KeysView.vue'
import ApiKeyForm from '@/components/user/ApiKeyForm.vue'
import OneTimeKeyDialog from '@/components/user/OneTimeKeyDialog.vue'
import { userApi } from '@/api/user'
import type { ApiKey, IssueKeyInput } from '@/api/types'

const { leaveGuards } = vi.hoisted(() => ({ leaveGuards: [] as Array<() => void> }))
vi.mock('@/api/user', () => ({ userApi: { keys: vi.fn(), issueKey: vi.fn(), updateKey: vi.fn(), revokeKey: vi.fn() } }))
vi.mock('vue-router', async importOriginal => ({
  ...await importOriginal<typeof import('vue-router')>(),
  onBeforeRouteLeave: vi.fn((guard: () => void) => leaveGuards.push(guard)),
}))
vi.mock('element-plus', async importOriginal => ({
  ...await importOriginal<typeof import('element-plus')>(),
  ElMessage: { success: vi.fn(), error: vi.fn(), warning: vi.fn() },
}))

const ButtonStub = { props: ['disabled', 'loading', 'nativeType'], emits: ['click'], template: '<button :type="nativeType || \'button\'" :disabled="disabled || loading" @click="$emit(\'click\')"><slot /></button>' }
const InputStub = { props: ['modelValue', 'type'], emits: ['update:modelValue'], template: '<textarea v-if="type === \'textarea\'" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" /><input v-else :type="type || \'text\'" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />' }
const SelectStub = { props: ['modelValue'], emits: ['update:modelValue', 'change'], template: '<select :value="modelValue" @change="$emit(\'update:modelValue\', $event.target.value); $emit(\'change\', $event.target.value)"><slot /></select>' }
const DialogStub = { props: ['modelValue'], emits: ['update:modelValue', 'close'], template: '<div v-if="modelValue" role="dialog"><slot /><slot name="footer" /></div>' }
const SlotStub = { template: '<div><slot /></div>' }
const TableStub = defineComponent({
  props: ['data'],
  setup(props) { provide('testRows', computed(() => props.data)); return {} },
  template: '<div><slot /></div>',
})
const ColumnStub = defineComponent({
  setup() { return { rows: inject<Ref<ApiKey[]>>('testRows') } },
  template: '<div><template v-for="row in rows" :key="row.id"><slot :row="row" /></template></div>',
})
const stubs = {
  'el-button': ButtonStub, 'el-input': InputStub, 'el-select': SelectStub,
  'el-option': { props: ['label', 'value'], template: '<option :value="value">{{ label }}</option>' },
  'el-dialog': DialogStub, 'el-alert': { props: ['title'], template: '<p>{{ title }}</p>' },
  'el-tag': SlotStub, 'el-table': TableStub, 'el-table-column': ColumnStub,
  'el-pagination': SlotStub, 'el-icon': SlotStub,
}
const configured: ApiKey = {
  id: 17, name: '生产环境', key_prefix: 'sk-123456', status: 'enabled',
  rate_limit_rpm: 37, concurrency_limit: 4, daily_spend_limit: 0,
  allowed_models: ['model-a', 'model-b'], ip_whitelist: ['203.0.113.0/24'],
  expires_at: '2099-12-31T23:00:00.000Z', last_used_at: null, created_at: '2026-12-08T00:00:00Z',
}
const blankInput: IssueKeyInput = {
  name: null, rate_limit_rpm: null, concurrency_limit: null, daily_spend_limit: null,
  allowed_models: [], ip_whitelist: [], expires_at: null,
}
function mountView() { return mount(KeysView, { global: { stubs, directives: { loading: () => {} } } }) }

beforeEach(() => {
  vi.clearAllMocks()
  leaveGuards.length = 0
  vi.mocked(userApi.keys).mockResolvedValue({ items: [configured], total: 1, page: 1, page_size: 20 })
  vi.mocked(userApi.updateKey).mockResolvedValue(null)
  vi.mocked(userApi.revokeKey).mockResolvedValue(null)
})

describe('KeysView', () => {
  it('loads paginated prefixes without a full-key copy action', async () => {
    const wrapper = mountView()
    await flushPromises()
    expect(userApi.keys).toHaveBeenCalledWith({ page: 1, page_size: 20 })
    expect(wrapper.text()).toContain('sk-123456…')
    expect(wrapper.text()).toContain('0.000000')
    expect(wrapper.findAll('button').some(button => button.text().includes('复制'))).toBe(false)
    wrapper.unmount()
  })

  it('renders nullable allowlists as unrestricted and sends complete arrays when toggling', async () => {
    const nullable: ApiKey = { ...configured, allowed_models: null, ip_whitelist: null }
    vi.mocked(userApi.keys).mockResolvedValueOnce({ items: [nullable], total: 1, page: 1, page_size: 20 })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain('全部在售模型')
    expect(wrapper.text()).toContain('不限来源 IP')
    await (wrapper.vm as any).toggleKey(nullable)
    expect(userApi.updateKey).toHaveBeenCalledWith(17, {
      name: '生产环境', status: 'disabled', rate_limit_rpm: 37, concurrency_limit: 4,
      daily_spend_limit: 0, allowed_models: [], ip_whitelist: [],
      expires_at: '2099-12-31T23:00:00.000Z',
    })
    wrapper.unmount()
  })

  it('sends the complete replacement configuration when disabling a key and preserves zero', async () => {
    const wrapper = mountView()
    await flushPromises()
    await (wrapper.vm as any).toggleKey(configured)
    expect(userApi.updateKey).toHaveBeenCalledWith(17, {
      name: '生产环境', status: 'disabled', rate_limit_rpm: 37, concurrency_limit: 4,
      daily_spend_limit: 0, allowed_models: ['model-a', 'model-b'],
      ip_whitelist: ['203.0.113.0/24'], expires_at: '2099-12-31T23:00:00.000Z',
    })
    wrapper.unmount()
  })

  it('retains explicit null and empty-array semantics when enabling a key', async () => {
    const wrapper = mountView()
    await flushPromises()
    await (wrapper.vm as any).toggleKey({ ...configured, ...blankInput, status: 'disabled' })
    expect(userApi.updateKey).toHaveBeenCalledWith(17, { ...blankInput, status: 'enabled' })
    wrapper.unmount()
  })

  it('sends a complete editable PUT and never edits a revoked key', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.openEdit(configured)
    await vm.saveKey({ ...blankInput, name: 'renamed', status: 'disabled' })
    expect(userApi.updateKey).toHaveBeenCalledWith(17, { ...blankInput, name: 'renamed', status: 'disabled' })
    vi.mocked(userApi.updateKey).mockClear()
    const revoked = { ...configured, status: 'revoked' }
    vm.openEdit(revoked)
    await vm.toggleKey(revoked)
    vm.openRevoke(revoked)
    expect(vm.formOpen).toBe(false)
    expect(vm.revokeTarget).toBeNull()
    expect(userApi.updateKey).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('keeps the plaintext only in the issuance dialog and destroys it immediately on close', async () => {
    const secret = 'sk-one-time-secret'
    vi.mocked(userApi.issueKey).mockResolvedValue({ ...configured, key: secret })
    const storageWrite = vi.spyOn(Storage.prototype, 'setItem')
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.openCreate()
    await vm.saveKey(blankInput)
    await flushPromises()
    expect(vm.oneTimeKey).toBe(secret)
    expect(wrapper.get('[data-testid="one-time-key"]').text()).toBe(secret)
    expect(JSON.stringify(vm.rows)).not.toContain(secret)
    expect(storageWrite).not.toHaveBeenCalled()
    await wrapper.findAll('button').find(button => button.text() === '我已保存，关闭')!.trigger('click')
    expect(vm.oneTimeKey).toBe('')
    expect(wrapper.findComponent(OneTimeKeyDialog).exists()).toBe(false)
    wrapper.unmount()
    storageWrite.mockRestore()
  })

  it('clears plaintext on route leave and ignores an issuance response arriving after leave or unmount', async () => {
    let resolveIssue!: (value: typeof configured & { key: string }) => void
    vi.mocked(userApi.issueKey).mockImplementation(() => new Promise(resolve => { resolveIssue = resolve }))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.openCreate()
    const saving = vm.saveKey(blankInput)
    leaveGuards.forEach(guard => guard())
    wrapper.unmount()
    resolveIssue({ ...configured, key: 'sk-too-late-secret' })
    await saving
    expect(vm.oneTimeKey).toBe('')
  })

  it('clears an already displayed key when leaving the route', async () => {
    vi.mocked(userApi.issueKey).mockResolvedValue({ ...configured, key: 'sk-secret-leave' })
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.saveKey(blankInput)
    expect(vm.oneTimeKey).toBe('sk-secret-leave')
    leaveGuards.forEach(guard => guard())
    expect(vm.oneTimeKey).toBe('')
    wrapper.unmount()
  })

  it('locks duplicate writes and only reloads the list after a failure', async () => {
    let rejectUpdate!: (reason: Error) => void
    vi.mocked(userApi.updateKey).mockImplementationOnce(() => new Promise((_resolve, reject) => { rejectUpdate = reject }))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    const first = vm.toggleKey(configured)
    await vm.toggleKey(configured)
    expect(userApi.updateKey).toHaveBeenCalledTimes(1)
    rejectUpdate(new Error('响应丢失'))
    await first
    expect(userApi.updateKey).toHaveBeenCalledTimes(1)
    expect(userApi.keys).toHaveBeenCalledTimes(2)
    expect(wrapper.text()).toContain('响应丢失')
    wrapper.unmount()
  })

  it('revokes only after confirmation and keeps a retry control for list failures', async () => {
    vi.mocked(userApi.keys).mockRejectedValueOnce(new Error('加载失败'))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain('加载失败')
    await wrapper.findAll('button').find(button => button.text() === '重新加载')!.trigger('click')
    await flushPromises()
    const vm = wrapper.vm as any
    vm.openRevoke(configured)
    expect(userApi.revokeKey).not.toHaveBeenCalled()
    await vm.revokeKey()
    expect(userApi.revokeKey).toHaveBeenCalledWith(17)
    expect(vm.revokeTarget).toBeNull()
    wrapper.unmount()
  })
})

describe('ApiKeyForm', () => {
  it('hydrates nullable server allowlists as blank inputs and submits explicit empty arrays', async () => {
    const initial: ApiKey = { ...configured, allowed_models: null, ip_whitelist: null }
    const wrapper = mount(ApiKeyForm, { props: { initial }, global: { stubs } })
    expect((wrapper.get('#key-models').element as HTMLTextAreaElement).value).toBe('')
    expect((wrapper.get('#key-ips').element as HTMLTextAreaElement).value).toBe('')
    await wrapper.get('form').trigger('submit')
    expect(wrapper.emitted('submit')?.[0]?.[0]).toEqual({
      name: '生产环境', status: 'enabled', rate_limit_rpm: 37, concurrency_limit: 4,
      daily_spend_limit: 0, allowed_models: [], ip_whitelist: [], expires_at: configured.expires_at,
    })
    wrapper.unmount()
  })

  it('normalizes defaults, zero limits, arrays and a future local expiry into the API contract', async () => {
    const wrapper = mount(ApiKeyForm, { global: { stubs } })
    await wrapper.get('#key-name').setValue('  测试  ')
    await wrapper.get('#key-daily-limit').setValue('0')
    await wrapper.get('#key-models').setValue(' model-a, model-b\nmodel-a ')
    await wrapper.get('#key-ips').setValue('203.0.113.1\n203.0.113.0/24')
    await wrapper.get('#key-expires').setValue('2099-01-01T12:30:00.000')
    await wrapper.get('form').trigger('submit')
    expect(wrapper.emitted('submit')?.[0]?.[0]).toEqual({
      name: '测试', rate_limit_rpm: null, concurrency_limit: null, daily_spend_limit: 0,
      allowed_models: ['model-a', 'model-b'], ip_whitelist: ['203.0.113.1', '203.0.113.0/24'],
      expires_at: new Date('2099-01-01T12:30:00.000').toISOString(),
    })
    wrapper.unmount()
  })

  it('rejects nonpositive and fractional integer limits, negative spending and past expiries', async () => {
    const wrapper = mount(ApiKeyForm, { global: { stubs } })
    const vm = wrapper.vm as any
    for (const [field, value] of [['rate_limit_rpm', '0'], ['concurrency_limit', '1.5'], ['daily_spend_limit', '-1'], ['expires_at', '2000-01-01T00:00']]) {
      Object.assign(vm.values, { rate_limit_rpm: '', concurrency_limit: '', daily_spend_limit: '', expires_at: '', [field!]: value })
      await wrapper.get('form').trigger('submit')
      expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    }
    expect(wrapper.emitted('submit')).toBeUndefined()
    wrapper.unmount()
  })

  it('submits all editable fields and clears optional values explicitly', async () => {
    const wrapper = mount(ApiKeyForm, { props: { initial: configured }, global: { stubs } })
    const vm = wrapper.vm as any
    Object.assign(vm.values, { name: '', status: 'disabled', rate_limit_rpm: '', concurrency_limit: '', daily_spend_limit: '', models: '', ips: '', expires_at: '' })
    await wrapper.get('form').trigger('submit')
    expect(wrapper.emitted('submit')?.[0]?.[0]).toEqual({ ...blankInput, status: 'disabled' })
    await wrapper.setProps({ busy: true })
    await wrapper.get('form').trigger('submit')
    expect(wrapper.emitted('submit')).toHaveLength(1)
    wrapper.unmount()
  })
})
