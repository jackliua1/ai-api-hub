import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { api, ApiError, tokenStorageKey } from '@/api/http'
import { useAuthStore, type Profile } from './auth'

vi.mock('@/api/http', async importOriginal => {
  const original = await importOriginal<typeof import('@/api/http')>()
  return { ...original, api: { get: vi.fn(), post: vi.fn(), postWithToken: vi.fn() } }
})
const profile: Profile = { id: 1, username: 'test-admin', role: 'admin', status: 'active', balance: 0, email: null, created_at: '2026-12-08T00:00:00Z', last_login_at: null, low_balance: null, available_tokens: null, frozen: null, arrears: null }
beforeEach(() => { setActivePinia(createPinia()); sessionStorage.clear(); vi.resetAllMocks() })

describe('session', () => {
  it('accepts user and admin sessions without confusing their roles', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ token: 'user-token', user: { ...profile, role: 'user' } })
    const auth = useAuthStore()
    await auth.login('user', 'password')
    expect(auth.user?.role).toBe('user')
    expect(sessionStorage.getItem(tokenStorageKey)).toBe('user-token')
  })
  it('restores an administrator from the server, without persisting profile data', async () => {
    sessionStorage.setItem(tokenStorageKey, 'test-token')
    vi.mocked(api.get).mockResolvedValueOnce(profile)
    const auth = useAuthStore()
    await auth.restore()
    expect(auth.user?.role).toBe('admin')
    expect(auth.initialized).toBe(true)
    expect(sessionStorage.length).toBe(1)
  })
  it('migrates the legacy admin token key to the neutral key', async () => {
    sessionStorage.setItem('ai-api-hub.admin.token', 'legacy-token')
    vi.mocked(api.get).mockResolvedValueOnce(profile)
    const auth = useAuthStore()
    await auth.restore()
    expect(sessionStorage.getItem(tokenStorageKey)).toBe('legacy-token')
    expect(sessionStorage.getItem('ai-api-hub.admin.token')).toBeNull()
  })
  it('clears an expired session', async () => {
    sessionStorage.setItem(tokenStorageKey, 'expired-token')
    vi.mocked(api.get).mockRejectedValueOnce(new ApiError('会话失效', 40100, 401))
    const auth = useAuthStore()
    await auth.restore()
    expect(auth.user).toBeNull()
    expect(sessionStorage.getItem(tokenStorageKey)).toBeNull()
  })
  it('retains the token on a transient connection failure so restoration can retry', async () => {
    sessionStorage.setItem(tokenStorageKey, 'test-token')
    vi.mocked(api.get).mockRejectedValueOnce(new ApiError('连接失败', -1, 0)).mockResolvedValueOnce(profile)
    const auth = useAuthStore()
    await expect(auth.restore()).rejects.toMatchObject({ status: 0 })
    expect(auth.initialized).toBe(false)
    await auth.restore()
    expect(auth.user?.id).toBe(1)
  })
  it('establishes an active registration session and leaves pending accounts signed out', async () => {
    const auth = useAuthStore()
    vi.mocked(api.post).mockResolvedValueOnce({ token: 'active-token', user: { ...profile, role: 'user' } })
    const active = await auth.register({ username: 'active', password: 'password', invite_code: '', agreed: true })
    expect(active.token).toBe('active-token')
    expect(sessionStorage.getItem(tokenStorageKey)).toBe('active-token')
    vi.mocked(api.post).mockResolvedValueOnce({ user: { ...profile, role: 'user', status: 'pending' } })
    const pending = await auth.register({ username: 'pending', password: 'password', invite_code: '', agreed: true })
    expect(pending.token).toBeUndefined()
    expect(auth.user).toBeNull()
    expect(sessionStorage.getItem(tokenStorageKey)).toBeNull()
  })
  it('ignores a late profile response after switching identities', async () => {
    sessionStorage.setItem(tokenStorageKey, 'token-a')
    let resolveProfile!: (value: Profile) => void
    vi.mocked(api.get).mockReturnValueOnce(new Promise<Profile>(resolve => { resolveProfile = resolve }))
    const auth = useAuthStore()
    const restoring = auth.restore()
    auth.clear()
    vi.mocked(api.post).mockResolvedValueOnce({ token: 'token-b', user: { ...profile, id: 2, username: 'user-b', role: 'user' } })
    await auth.login('user-b', 'password')
    resolveProfile({ ...profile, id: 1, username: 'user-a' })
    await restoring
    expect(auth.user?.username).toBe('user-b')
    expect(sessionStorage.getItem(tokenStorageKey)).toBe('token-b')
  })
  it('logout sends only its captured token and does not clear a later session', async () => {
    sessionStorage.setItem(tokenStorageKey, 'token-a')
    let finishLogout!: () => void
    vi.mocked(api.postWithToken).mockReturnValueOnce(new Promise<null>(resolve => { finishLogout = () => resolve(null) }))
    const auth = useAuthStore()
    const logout = auth.logout()
    expect(sessionStorage.getItem(tokenStorageKey)).toBeNull()
    vi.mocked(api.post).mockResolvedValueOnce({ token: 'token-b', user: { ...profile, id: 2, username: 'user-b', role: 'user' } })
    await auth.login('user-b', 'password')
    finishLogout()
    await logout
    expect(api.postWithToken).toHaveBeenCalledWith('/api/auth/logout', undefined, 'token-a')
    expect(sessionStorage.getItem(tokenStorageKey)).toBe('token-b')
    expect(auth.user?.username).toBe('user-b')
  })
  it('clears local state even when logout fails', async () => {
    sessionStorage.setItem(tokenStorageKey, 'test-token')
    vi.mocked(api.postWithToken).mockRejectedValueOnce(new Error('connection failed'))
    const auth = useAuthStore()
    await expect(auth.logout()).rejects.toThrow()
    expect(sessionStorage.getItem(tokenStorageKey)).toBeNull()
  })
})
