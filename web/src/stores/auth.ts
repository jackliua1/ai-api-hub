import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api, ApiError, cancelPendingReads, getSessionToken, removeSessionToken, setSessionToken } from '@/api/http'
import { userApi } from '@/api/user'
import type { Profile } from '@/api/types'
export type { Profile } from '@/api/types'

interface SessionResponse {
  token?: string
  user: Profile
}

interface RegisterInput {
  username: string
  password: string
  invite_code?: string
  agreed: boolean
}

export const useAuthStore = defineStore('auth', () => {
  const user = ref<Profile | null>(null)
  const initialized = ref(false)
  let sessionVersion = 0
  let restoring: { token: string; version: number; promise: Promise<void> } | undefined

  function clear() {
    sessionVersion += 1
    restoring = undefined
    cancelPendingReads()
    removeSessionToken()
    user.value = null
    initialized.value = true
  }

  async function login(username: string, password: string) {
    const version = ++sessionVersion
    const result = await api.post<SessionResponse>('/api/auth/login', { username, password })
    if (version !== sessionVersion) throw new ApiError('登录操作已取消', -2, 0)
    if (!result.token) throw new ApiError('服务器未返回登录凭证', -1, 0)
    setSessionToken(result.token)
    user.value = result.user
    initialized.value = true
    return result.user
  }

  async function register(input: RegisterInput) {
    const version = ++sessionVersion
    const result = await api.post<SessionResponse>('/api/auth/register', input)
    if (version !== sessionVersion) throw new ApiError('注册操作已取消', -2, 0)
    if (result.token) {
      setSessionToken(result.token)
      user.value = result.user
    } else {
      removeSessionToken()
      user.value = null
    }
    initialized.value = true
    return result
  }

  async function restore() {
    if (initialized.value) return
    const token = getSessionToken()
    if (!token) {
      user.value = null
      initialized.value = true
      return
    }
    if (restoring?.token === token && restoring.version === sessionVersion) return restoring.promise

    const version = sessionVersion
    const run: { token: string; version: number; promise: Promise<void> } = {
      token,
      version,
      promise: Promise.resolve(),
    }
    run.promise = (async () => {
      try {
        const profile = await userApi.profile()
        if (version !== sessionVersion || getSessionToken() !== token) return
        user.value = profile
        initialized.value = true
      } catch (error) {
        if (version !== sessionVersion || getSessionToken() !== token) return
        if (error instanceof ApiError && [401, 403].includes(error.status)) {
          clear()
          return
        }
        throw error
      } finally {
        if (restoring === run) restoring = undefined
      }
    })()
    restoring = run
    return run.promise
  }

  async function refreshProfile() {
    const token = getSessionToken()
    if (!token) {
      user.value = null
      initialized.value = true
      return null
    }
    const version = sessionVersion
    const profile = await userApi.profile()
    if (version !== sessionVersion || getSessionToken() !== token) return null
    user.value = profile
    initialized.value = true
    return profile
  }

  async function logout() {
    const token = getSessionToken()
    clear()
    if (token) await api.postWithToken('/api/auth/logout', undefined, token)
  }

  return { user, initialized, login, register, restore, refreshProfile, logout, clear }
})
