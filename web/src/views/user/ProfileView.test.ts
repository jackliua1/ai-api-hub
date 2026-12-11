import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import ProfileView from './ProfileView.vue'
import { userApi } from '@/api/user'
import { ApiError, getSessionToken, removeSessionToken, setSessionToken } from '@/api/http'
import { ElMessage } from 'element-plus'
import type { Profile } from '@/api/types'

const { auth, replace } = vi.hoisted(() => ({ auth: { user: { id: 7 } as { id: number } | null, clear: vi.fn() }, replace: vi.fn() }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('vue-router', async importOriginal => ({
  ...await importOriginal<typeof import('vue-router')>(),
  useRouter: () => ({ replace }),
}))
vi.mock('@/api/user', () => ({ userApi: { profile: vi.fn(), keys: vi.fn(), changePassword: vi.fn() } }))
vi.mock('element-plus', async importOriginal => ({
  ...await importOriginal<typeof import('element-plus')>(),
  ElMessage: { success: vi.fn(), error: vi.fn(), warning: vi.fn() },
}))

const profile: Profile = {
  id: 7, username: 'alice', role: 'user', status: 'active', balance: 12.345678,
  email: 'alice@example.com', last_login_at: null, created_at: '2026-12-08T00:00:00Z',
  frozen: null, available_tokens: null, low_balance: null, arrears: null,
}
const SlotStub = { template: '<div><slot /></div>' }
function mountView() {
  return mount(ProfileView, {
    global: { stubs: {
      'el-button': { props: ['disabled', 'loading', 'nativeType'], emits: ['click'], template: '<button :type="nativeType || \'button\'" :disabled="disabled || loading" @click="$emit(\'click\')"><slot /></button>' },
      'el-input': { props: ['modelValue', 'type'], emits: ['update:modelValue'], template: '<input :type="type || \'text\'" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />' },
      'el-tag': SlotStub, 'el-skeleton': SlotStub, 'el-empty': { props: ['description'], template: '<p>{{ description }}</p>' },
      ThemePicker: { template: '<button type="button">主题</button>' },
    } },
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  removeSessionToken()
  setSessionToken('profile-session-a')
  auth.user = { id: 7 }
  auth.clear.mockImplementation(() => { removeSessionToken(); auth.user = null })
  vi.mocked(userApi.profile).mockResolvedValue(profile)
  vi.mocked(userApi.keys).mockResolvedValue({ items: [], total: 53, page: 1, page_size: 1 })
  vi.mocked(userApi.changePassword).mockResolvedValue(null)
  replace.mockResolvedValue(undefined)
})
afterEach(() => { removeSessionToken() })

async function fillPassword(wrapper: ReturnType<typeof mountView>, oldPassword = 'current pass', newPassword = 'new pass 123') {
  await wrapper.get('#profile-old-password').setValue(oldPassword)
  await wrapper.get('#profile-new-password').setValue(newPassword)
  await wrapper.get('#profile-confirmation').setValue(newPassword)
}

describe('ProfileView', () => {
  it('shows real profile fields and uses the server total without inventing enabled-key counts', async () => {
    const wrapper = mountView()
    await flushPromises()
    expect(userApi.profile).toHaveBeenCalledTimes(1)
    expect(userApi.keys).toHaveBeenCalledWith({ page: 1, page_size: 1 })
    expect(wrapper.text()).toContain('alice@example.com')
    expect(wrapper.text()).toContain('12.345678')
    expect(wrapper.get('[data-testid="key-total"]').text()).toContain('53')
    expect(wrapper.text()).not.toContain('启用 0')
    expect(wrapper.text()).not.toContain('邀请人')
    expect(wrapper.text()).toContain('暂无数据')
    wrapper.unmount()
  })

  it('displays populated derived fields without treating false and zero as missing data', async () => {
    vi.mocked(userApi.profile).mockResolvedValueOnce({
      ...profile, frozen: 0, available_tokens: 0, low_balance: false, arrears: false,
    })
    const wrapper = mountView()
    await flushPromises()
    const details = Object.fromEntries(wrapper.findAll('.profile-details > div').map(row => [row.get('dt').text(), row.get('dd').text()]))
    expect(details['冻结金额']).toBe('¥ 0.000000')
    expect(details['可用 Token']).toBe('0')
    expect(details['余额提醒']).toBe('余额正常')
    expect(details['欠费状态']).toBe('无欠费')
    expect(wrapper.text()).not.toContain('暂无数据')
    wrapper.unmount()
  })

  it('requires the current password, a valid new password and matching confirmation', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as any
    await vm.changePassword()
    expect(wrapper.text()).toContain('请输入当前密码')
    vm.values.old_password = 'current pass'
    vm.values.new_password = 'short'
    await vm.changePassword()
    expect(wrapper.text()).toContain('至少 8 个字符')
    vm.values.new_password = 'new pass 123'
    vm.values.confirmation = 'different'
    await vm.changePassword()
    expect(wrapper.text()).toContain('两次输入的新密码不一致')
    expect(userApi.changePassword).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('keeps the session and the form open when a 401 means the old password is wrong', async () => {
    vi.mocked(userApi.changePassword).mockRejectedValueOnce(new ApiError('旧密码错误', 40100, 401))
    const wrapper = mountView()
    await flushPromises()
    await fillPassword(wrapper)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(userApi.changePassword).toHaveBeenCalledWith({ old_password: 'current pass', new_password: 'new pass 123' })
    expect(wrapper.text()).toContain('旧密码错误')
    expect(auth.clear).not.toHaveBeenCalled()
    expect(replace).not.toHaveBeenCalled()
    expect((wrapper.vm as any).busy).toBe(false)
    wrapper.unmount()
  })

  it('preserves password whitespace, omits confirmation, then clears secrets and redirects only after success', async () => {
    const wrapper = mountView()
    await flushPromises()
    await fillPassword(wrapper, ' old password ', ' new password ')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(userApi.changePassword).toHaveBeenCalledWith({ old_password: ' old password ', new_password: ' new password ' })
    expect(auth.clear).toHaveBeenCalledTimes(1)
    expect(replace).toHaveBeenCalledWith('/login')
    expect(ElMessage.success).toHaveBeenCalledWith(expect.stringContaining('请使用新密码重新登录'))
    expect((wrapper.vm as any).values).toEqual({ old_password: '', new_password: '', confirmation: '' })
    wrapper.unmount()
  })

  it('clears the same invalidated session after leaving the page without showing a toast or navigating', async () => {
    let resolveChange!: (result: null) => void
    vi.mocked(userApi.changePassword).mockImplementationOnce(() => new Promise(resolve => { resolveChange = resolve }))
    const wrapper = mountView()
    await flushPromises()
    await fillPassword(wrapper)
    const pending = (wrapper.vm as any).changePassword()
    wrapper.unmount()
    expect(getSessionToken()).toBe('profile-session-a')
    resolveChange(null)
    await pending
    expect(auth.clear).toHaveBeenCalledTimes(1)
    expect(getSessionToken()).toBeNull()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(replace).not.toHaveBeenCalled()
  })

  it('preserves a new login token when an old password-change success arrives after leaving, even for the same user', async () => {
    let resolveChange!: (result: null) => void
    vi.mocked(userApi.changePassword).mockImplementationOnce(() => new Promise(resolve => { resolveChange = resolve }))
    const wrapper = mountView()
    await flushPromises()
    await fillPassword(wrapper)
    const pending = (wrapper.vm as any).changePassword()
    wrapper.unmount()
    // A later login for user 7 is still a distinct session and must survive.
    setSessionToken('profile-session-b')
    auth.user = { id: 7 }
    resolveChange(null)
    await pending
    expect(auth.clear).not.toHaveBeenCalled()
    expect(getSessionToken()).toBe('profile-session-b')
    expect(auth.user).toEqual({ id: 7 })
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(replace).not.toHaveBeenCalled()
  })

  it('locks duplicate password changes while the first request is pending', async () => {
    let resolveChange!: (result: null) => void
    vi.mocked(userApi.changePassword).mockImplementationOnce(() => new Promise(resolve => { resolveChange = resolve }))
    const wrapper = mountView()
    await flushPromises()
    await fillPassword(wrapper)
    const vm = wrapper.vm as any
    const first = vm.changePassword()
    await vm.changePassword()
    expect(userApi.changePassword).toHaveBeenCalledTimes(1)
    expect(auth.clear).not.toHaveBeenCalled()
    resolveChange(null)
    await first
    expect(auth.clear).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('independently retries profile and key-count failures without presenting a zero count', async () => {
    vi.mocked(userApi.profile).mockRejectedValueOnce(new Error('资料加载失败'))
    vi.mocked(userApi.keys).mockRejectedValueOnce(new Error('密钥统计失败'))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain('资料加载失败')
    expect(wrapper.text()).toContain('密钥总数加载失败')
    await (wrapper.vm as any).load()
    await flushPromises()
    expect(wrapper.get('[data-testid="key-total"]').text()).toContain('53')
    expect(wrapper.text()).not.toContain('资料加载失败')
    wrapper.unmount()
  })

  it('clears password fields when the page is destroyed', async () => {
    const wrapper = mountView()
    await flushPromises()
    await fillPassword(wrapper)
    const vm = wrapper.vm as any
    wrapper.unmount()
    expect(vm.values).toEqual({ old_password: '', new_password: '', confirmation: '' })
  })
})
