import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UsersView from './UsersView.vue'
import { operationsApi } from '@/api/operations'

vi.mock('@/api/operations', () => ({
  emptyPage: <T>() => ({ items: [], total: 0, page: 1, page_size: 20 }),
  operationsApi: {
    users: vi.fn(),
    createUser: vi.fn(),
    user: vi.fn(),
    updateUser: vi.fn(),
    userTransactions: vi.fn(),
    kickUser: vi.fn(),
    resetPassword: vi.fn(),
    userKeys: vi.fn(),
    issueUserKey: vi.fn(),
    revokeUserKey: vi.fn(),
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

const page = {
  items: [{
    id: 7, username: 'alice', role: 'user', status: 'active', balance: 12,
    email: null, last_login_at: null, created_at: '2026-12-08T00:00:00Z',
    invited_by: null, invited_by_name: null, remark: null, total_spent: 4,
    today_spend: 1, key_count: 0, signup_source: 'invite',
  }],
  total: 1, page: 1, page_size: 20,
}

const transactions = { items: [], total: 0, page: 1, page_size: 10 }
const keys = { items: [], total: 0, page: 1, page_size: 10 }

const ButtonStub = { emits: ['click'], template: '<button @click="$emit(\'click\')"><slot /></button>' }
const InputStub = { props: ['modelValue'], emits: ['update:modelValue', 'clear'], template: '<input :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" @keyup="$emit(\'keyup\', $event)" @keyup.enter="$emit(\'keyup.enter\', $event)" />' }
const SelectStub = { props: ['modelValue'], emits: ['update:modelValue', 'change'], template: '<select :value="modelValue" @change="$emit(\'update:modelValue\', $event.target.value); $emit(\'change\', $event.target.value)"><slot /></select>' }
const DialogStub = { props: ['modelValue'], template: '<div v-if="modelValue"><slot /><slot name="footer" /></div>' }
const NoopStub = { template: '<div><slot /></div>' }
const TableStub = { template: '<div><slot /></div>', methods: { clearSelection() {} } }

function mountView() {
  return mount(UsersView, {
    global: {
      stubs: {
        'el-button': ButtonStub,
        'el-input': InputStub,
        'el-select': SelectStub,
        'el-option': NoopStub,
        'el-input-number': InputStub,
        'el-form': NoopStub,
        'el-form-item': NoopStub,
        'el-alert': NoopStub,
        'el-dialog': DialogStub,
        'el-drawer': DialogStub,
        'el-table': TableStub,
        'el-table-column': { template: '<div />' },
        'el-pagination': NoopStub,
        'el-descriptions': NoopStub,
        'el-descriptions-item': NoopStub,
        'el-icon': NoopStub,
      },
    },
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(operationsApi.users).mockResolvedValue(page)
})

describe('UsersView', () => {
  it('loads the first page with the real list filters and reloads on enter search', async () => {
    const wrapper = mountView()
    await flushPromises()
    expect(operationsApi.users).toHaveBeenCalledWith({ q: '', status: 'all', role: 'all', page: 1, page_size: 20 })

    const input = wrapper.find('input')
    await input.setValue('alice')
    await input.trigger('keyup.enter')
    await flushPromises()
    expect(operationsApi.users).toHaveBeenLastCalledWith({ q: 'alice', status: 'all', role: 'all', page: 1, page_size: 20 })
  })

  it('keeps the error state available for retry when the list request fails', async () => {
    vi.mocked(operationsApi.users).mockRejectedValueOnce(new Error('network unavailable')).mockResolvedValueOnce(page)
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain('network unavailable')
    const retry = wrapper.findAll('button').find(button => button.text() === '重新加载')
    expect(retry).toBeDefined()
    await retry!.trigger('click')
    await flushPromises()
    expect(operationsApi.users).toHaveBeenCalledTimes(2)
    expect(wrapper.text()).not.toContain('network unavailable')
  })
  it('requires a non-zero balance delta and a reason before sending money actions', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.openBalance(page.items[0])

    vm.balanceForm.delta = 0
    vm.balanceForm.reason = 'manual correction'
    await vm.adjustBalance()
    expect(operationsApi.updateUser).not.toHaveBeenCalled()

    vm.balanceForm.delta = 2
    vm.balanceForm.reason = ''
    await vm.adjustBalance()
    expect(operationsApi.updateUser).not.toHaveBeenCalled()
  })

  it('does not retry a failed balance action and reads the actual user state and ledger', async () => {
    vi.mocked(operationsApi.updateUser).mockRejectedValueOnce(new Error('balance request failed'))
    vi.mocked(operationsApi.user).mockResolvedValue(page.items[0])
    vi.mocked(operationsApi.userTransactions).mockResolvedValue(transactions)
    vi.mocked(operationsApi.userKeys).mockResolvedValue(keys)
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.openBalance(page.items[0])
    vm.balanceForm.delta = -3.5
    vm.balanceForm.reason = 'manual correction'

    await vm.adjustBalance()
    await flushPromises()

    expect(operationsApi.updateUser).toHaveBeenCalledTimes(1)
    expect(operationsApi.updateUser).toHaveBeenCalledWith(7, { balance_delta: -3.5, reason: 'manual correction' })
    expect(operationsApi.user).toHaveBeenCalledWith(7)
    expect(operationsApi.userTransactions).toHaveBeenCalledWith(7, { page: 1, page_size: 10, range: '7d' })
    expect(operationsApi.userKeys).toHaveBeenCalledWith(7, { page: 1, page_size: 10 })
  })

  it('keeps plaintext Key only in the issuance dialog and clears it when closed', async () => {
    vi.mocked(operationsApi.user).mockResolvedValue(page.items[0])
    vi.mocked(operationsApi.userTransactions).mockResolvedValue(transactions)
    vi.mocked(operationsApi.userKeys).mockResolvedValue(keys)
    vi.mocked(operationsApi.issueUserKey).mockResolvedValue({ id: 9, name: null, key_prefix: 'sk-secre', status: 'enabled', rate_limit_rpm: null, concurrency_limit: null, daily_spend_limit: null, allowed_models: [], ip_whitelist: [], expires_at: null, last_used_at: null, created_at: '2026-12-08T00:00:00Z', key: 'sk-secret-once' })
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.openDetail(page.items[0])
    vm.openIssueKey()
    await vm.issueKey()
    expect(operationsApi.issueUserKey).toHaveBeenCalledWith(7, expect.objectContaining({ allowed_models: [], ip_whitelist: [], expires_at: null }))
    expect(vm.issuedKey.key).toBe('sk-secret-once')
    vm.issuedClosed()
    expect(vm.issuedKey).toBeNull()
  })

  it('batch-disables selected users one by one and reports partial failures', async () => {
    const batch = {
      items: [
        { ...page.items[0], id: 7, status: 'active' },
        { ...page.items[0], id: 8, username: 'bob', status: 'active' },
      ],
      total: 2, page: 1, page_size: 20,
    }
    vi.mocked(operationsApi.users).mockResolvedValue(batch)
    vi.mocked(operationsApi.updateUser).mockResolvedValueOnce(batch.items[0]).mockRejectedValueOnce(new Error('status conflict'))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any

    vm.onSelectionChange(batch.items)
    await vm.batchSetStatus('disabled')
    await flushPromises()

    expect(operationsApi.updateUser).toHaveBeenCalledWith(7, { status: 'disabled' })
    expect(operationsApi.updateUser).toHaveBeenCalledWith(8, { status: 'disabled' })
    expect(operationsApi.users).toHaveBeenCalledTimes(2)
    expect(vm.selection).toEqual([])
  })

  it('refuses batch operations that would touch admin accounts', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any

    vm.onSelectionChange([{ ...page.items[0], id: 9, role: 'admin', status: 'active' }])
    await vm.batchSetStatus('disabled')
    await flushPromises()

    expect(operationsApi.updateUser).not.toHaveBeenCalled()
    expect(vm.batchBusy).toBe(false)
  })

  it('sends the sort and order chosen on the table to the list request', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any

    vm.onSortChange({ prop: 'balance', order: 'ascending' })
    await flushPromises()
    expect(operationsApi.users).toHaveBeenLastCalledWith({ q: '', status: 'all', role: 'all', page: 1, page_size: 20, sort: 'balance', order: 'asc' })
  })
})
