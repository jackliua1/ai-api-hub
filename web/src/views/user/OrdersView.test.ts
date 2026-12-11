import { computed, defineComponent, inject, provide, type Ref } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import OrdersView from './OrdersView.vue'
import { userApi } from '@/api/user'
import type { UserOrder } from '@/api/types'

const { auth } = vi.hoisted(() => ({ auth: { user: { balance: 12.345678 }, refreshProfile: vi.fn() } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/api/user', () => ({ userApi: { orders: vi.fn(), createOrder: vi.fn(), cancelOrder: vi.fn() } }))
vi.mock('element-plus', async importOriginal => ({
  ...await importOriginal<typeof import('element-plus')>(),
  ElMessage: { success: vi.fn(), error: vi.fn(), warning: vi.fn() },
}))

const ButtonStub = { props: ['disabled', 'loading', 'nativeType'], emits: ['click'], template: '<button :type="nativeType || \'button\'" :disabled="disabled || loading" @click="$emit(\'click\')"><slot /></button>' }
const InputStub = { props: ['modelValue', 'type'], emits: ['update:modelValue'], template: '<textarea v-if="type === \'textarea\'" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" /><input v-else :type="type || \'text\'" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />' }
const SlotStub = { template: '<div><slot /></div>' }
const TableStub = defineComponent({
  props: ['data'], setup(props) { provide('testRows', computed(() => props.data)); return {} },
  template: '<div><slot /></div>',
})
const ColumnStub = defineComponent({
  setup() { return { rows: inject<Ref<UserOrder[]>>('testRows') } },
  template: '<div><template v-for="row in rows" :key="row.id"><slot :row="row" /></template></div>',
})
const stubs = {
  'el-button': ButtonStub, 'el-input': InputStub, 'el-tag': SlotStub,
  'el-dialog': { props: ['modelValue'], template: '<div v-if="modelValue" role="dialog"><slot /><slot name="footer" /></div>' },
  'el-alert': { props: ['title', 'description'], template: '<div>{{ title }} {{ description }}</div>' },
  'el-table': TableStub, 'el-table-column': ColumnStub, 'el-pagination': SlotStub, 'el-icon': SlotStub,
}
const pending: UserOrder = {
  id: 9, order_no: '202612081200000009', amount: 123.456789, payment_method: 'manual', status: 'pending',
  proof_image_url: 'proofs/internal-history.png', contact_remark: '尾号1234', reject_reason: null,
  confirmed_at: null, created_at: '2026-12-08T12:00:00Z',
}
const NativeURL = URL
function mountView() { return mount(OrdersView, { global: { stubs, directives: { loading: () => {} } } }) }
async function chooseProof(wrapper: VueWrapper, file: File) {
  const input = wrapper.get<HTMLInputElement>('#recharge-proof')
  Object.defineProperty(input.element, 'files', { configurable: true, value: [file] })
  await input.trigger('change')
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.stubGlobal('URL', class extends NativeURL {
    static createObjectURL = vi.fn(() => 'blob:local-proof')
    static revokeObjectURL = vi.fn()
  })
  vi.mocked(userApi.orders).mockResolvedValue({ items: [pending], total: 1, page: 1, page_size: 20 })
  vi.mocked(userApi.createOrder).mockResolvedValue(pending)
  vi.mocked(userApi.cancelOrder).mockResolvedValue(null)
  auth.refreshProfile.mockResolvedValue(undefined)
})
afterEach(() => { vi.unstubAllGlobals() })

describe('OrdersView', () => {
  it('loads real orders and tells users to confirm payment details without fetching internal proof paths', async () => {
    const wrapper = mountView()
    await flushPromises()
    expect(userApi.orders).toHaveBeenCalledWith({ page: 1, page_size: 20 })
    expect(auth.refreshProfile).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('先联系运营确认收款信息')
    expect(wrapper.text()).toContain('123.456789')
    expect(wrapper.text()).toContain('已提交凭证')
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.html()).not.toContain('proofs/internal-history.png')
    wrapper.unmount()
  })

  it('submits a manual FormData payload and releases the local preview after creation', async () => {
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('#recharge-amount').setValue('123.456789')
    await wrapper.get('#recharge-remark').setValue('  尾号1234  ')
    const file = new File(['image content'], 'transfer.jpeg', { type: 'image/jpeg' })
    await chooseProof(wrapper, file)
    expect(wrapper.get('img').attributes('src')).toBe('blob:local-proof')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(userApi.createOrder).toHaveBeenCalledTimes(1)
    const data = vi.mocked(userApi.createOrder).mock.calls[0]![0]
    expect(data).toBeInstanceOf(FormData)
    expect(data.get('amount')).toBe('123.456789')
    expect(data.get('payment_method')).toBe('manual')
    expect(data.get('contact_remark')).toBe('尾号1234')
    expect((data.get('proof') as File).name).toBe('transfer.jpeg')
    expect((data.get('proof') as File).size).toBe(file.size)
    expect(Array.from(data.keys()).sort()).toEqual(['amount', 'contact_remark', 'payment_method', 'proof'])
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:local-proof')
    expect((wrapper.vm as any).proofFile).toBeNull()
    expect((wrapper.vm as any).values.amount).toBe('')
    wrapper.unmount()
  })

  it('accepts optional proof and rejects invalid amounts before writing', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    for (const amount of ['', '0', '-2', 'NaN', '1.0000001']) {
      vm.values.amount = amount
      await vm.createOrder()
    }
    expect(userApi.createOrder).not.toHaveBeenCalled()
    vm.values.amount = '0.000001'
    await vm.createOrder()
    const data = vi.mocked(userApi.createOrder).mock.calls[0]![0]
    expect(data.has('proof')).toBe(false)
    wrapper.unmount()
  })

  it('validates proof extension, MIME and the 5 MiB size limit and releases replaced previews', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await chooseProof(wrapper, new File(['ok'], 'transfer.png', { type: 'image/png' }))
    await chooseProof(wrapper, new File(['wrong'], 'transfer.svg', { type: 'image/svg+xml' }))
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:local-proof')
    expect(vm.proofFile).toBeNull()
    expect(wrapper.text()).toContain('仅支持 JPG')
    await chooseProof(wrapper, new File(['wrong'], 'fake.png', { type: 'text/plain' }))
    expect(vm.proofFile).toBeNull()
    await chooseProof(wrapper, new File([new Uint8Array(5 * 1024 * 1024 + 1)], 'big.webp', { type: 'image/webp' }))
    expect(wrapper.text()).toContain('不超过 5 MiB')
    vm.values.amount = '100'
    await vm.createOrder()
    expect(userApi.createOrder).not.toHaveBeenCalled()
    await chooseProof(wrapper, new File([new Uint8Array(5 * 1024 * 1024)], 'limit.webp', { type: 'image/webp' }))
    expect(vm.proofFile?.size).toBe(5 * 1024 * 1024)
    wrapper.unmount()
    expect(URL.revokeObjectURL).toHaveBeenCalledTimes(2)
  })

  it('does not automatically replay a failed create and rereads orders and profile before acknowledgement', async () => {
    vi.mocked(userApi.createOrder).mockRejectedValueOnce(new Error('响应超时'))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.values.amount = '100'
    await vm.createOrder()
    expect(userApi.createOrder).toHaveBeenCalledTimes(1)
    expect(userApi.orders).toHaveBeenCalledTimes(2)
    expect(auth.refreshProfile).toHaveBeenCalledTimes(2)
    expect(vm.uncertain).toBe(true)
    expect(wrapper.text()).toContain('响应超时')
    await vm.createOrder()
    vm.openCancel(pending)
    expect(userApi.createOrder).toHaveBeenCalledTimes(1)
    expect(vm.cancelTarget).toBeNull()
    await wrapper.findAll('button').find(button => button.text() === '已核对最新订单和余额，继续操作')!.trigger('click')
    expect(vm.uncertain).toBe(false)
    wrapper.unmount()
  })

  it('keeps uncertain writes locked if a reconciliation read fails and exposes safe read retries', async () => {
    vi.mocked(userApi.createOrder).mockRejectedValueOnce(new Error('提交失败'))
    const wrapper = mountView()
    await flushPromises()
    vi.mocked(userApi.orders).mockRejectedValueOnce(new Error('订单回读失败'))
    auth.refreshProfile.mockRejectedValueOnce(new Error('余额回读失败'))
    const vm = wrapper.vm as any
    vm.values.amount = '100'
    await vm.createOrder()
    vm.acknowledgeState()
    expect(vm.uncertain).toBe(true)
    expect(wrapper.text()).toContain('订单回读失败')
    expect(wrapper.text()).toContain('余额回读失败')
    await vm.refreshState()
    vm.acknowledgeState()
    expect(vm.uncertain).toBe(false)
    expect(userApi.createOrder).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('requires cancellation confirmation and never cancels a processed order', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.openCancel({ ...pending, status: 'confirmed' })
    expect(vm.cancelTarget).toBeNull()
    vm.openCancel(pending)
    expect(userApi.cancelOrder).not.toHaveBeenCalled()
    await flushPromises()
    expect(wrapper.text()).toContain('取消后不会自动退款')
    await wrapper.findAll('button').find(button => button.text() === '确认取消订单')!.trigger('click')
    await flushPromises()
    expect(userApi.cancelOrder).toHaveBeenCalledWith(9)
    expect(vm.cancelTarget).toBeNull()
    expect(userApi.orders).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('does not replay a failed cancel and refreshes both financial reads', async () => {
    vi.mocked(userApi.cancelOrder).mockRejectedValueOnce(new Error('订单状态已变化'))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.openCancel(pending)
    await vm.cancelOrder()
    await vm.cancelOrder()
    expect(userApi.cancelOrder).toHaveBeenCalledTimes(1)
    expect(userApi.orders).toHaveBeenCalledTimes(2)
    expect(auth.refreshProfile).toHaveBeenCalledTimes(2)
    expect(vm.uncertain).toBe(true)
    expect(vm.cancelTarget).toBeNull()
    wrapper.unmount()
  })

  it('blocks duplicate submits while a write is pending', async () => {
    let resolveOrder!: (order: UserOrder) => void
    vi.mocked(userApi.createOrder).mockImplementationOnce(() => new Promise(resolve => { resolveOrder = resolve }))
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    vm.values.amount = '100'
    const first = vm.createOrder()
    await vm.createOrder()
    expect(userApi.createOrder).toHaveBeenCalledTimes(1)
    resolveOrder(pending)
    await first
    wrapper.unmount()
  })

  it('shows rejection reasons and paginates independently of the create form', async () => {
    vi.mocked(userApi.orders).mockResolvedValueOnce({ items: [{ ...pending, status: 'rejected', reject_reason: '金额不一致' }], total: 24, page: 1, page_size: 20 })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain('拒绝原因：金额不一致')
    const vm = wrapper.vm as any
    vm.page = 2
    await vm.load()
    expect(userApi.orders).toHaveBeenLastCalledWith({ page: 2, page_size: 20 })
    wrapper.unmount()
  })
})
