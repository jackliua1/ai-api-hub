import axios, { type AxiosRequestConfig } from 'axios'
import type { Page } from './types'
export type { Page } from './types'

export const tokenStorageKey = 'ai-api-hub.token'
export const legacyTokenStorageKeys = ['ai-api-hub.admin.token'] as const

export function getSessionToken() {
  const current = sessionStorage.getItem(tokenStorageKey)
  if (current) {
    for (const key of legacyTokenStorageKeys) sessionStorage.removeItem(key)
    return current
  }
  for (const key of legacyTokenStorageKeys) {
    const legacy = sessionStorage.getItem(key)
    if (!legacy) continue
    sessionStorage.setItem(tokenStorageKey, legacy)
    sessionStorage.removeItem(key)
    return legacy
  }
  return null
}

export function setSessionToken(token: string) {
  sessionStorage.setItem(tokenStorageKey, token)
  for (const key of legacyTokenStorageKeys) sessionStorage.removeItem(key)
}

export function removeSessionToken() {
  sessionStorage.removeItem(tokenStorageKey)
  for (const key of legacyTokenStorageKeys) sessionStorage.removeItem(key)
}

export class ApiError extends Error {
  constructor(message: string, public code: number, public status: number) { super(message); this.name = 'ApiError' }
}
export function resolveRequestToken(explicitAuthorization: unknown, currentToken: string | null) {
  if (explicitAuthorization == null || explicitAuthorization === '') return currentToken
  if (typeof explicitAuthorization !== 'string') return null
  const match = /^Bearer\s+(.+)$/i.exec(explicitAuthorization)
  return match?.[1] ?? null
}
export function isSessionFailure(status: number, code: number, path: string) {
  const endpoint = path.split(/[?#]/, 1)[0]
  return status === 401 && code === 40100 && !['/api/auth/login', '/api/auth/register', '/api/auth/logout', '/api/user/password'].includes(endpoint)
}
export function shouldExpireSession(requestToken: string | undefined, currentToken: string | null, status: number, code: number, path: string) {
  return Boolean(requestToken && requestToken === currentToken && isSessionFailure(status, code, path))
}
const client = axios.create({ timeout: 45000 })
const pendingReads = new Set<AbortController>()
const requestTokens = new WeakMap<object, string>()
export function cancelPendingReads() {
  for (const controller of pendingReads) controller.abort()
  pendingReads.clear()
}
client.interceptors.request.use(config => {
  const explicitAuthorization = config.headers.get('Authorization')
  const explicitToken = typeof explicitAuthorization === 'string' ? explicitAuthorization.replace(/^Bearer\s+/i, '') : undefined
  const token = explicitToken || getSessionToken()
  if (token) {
    if (!explicitAuthorization) config.headers.Authorization = `Bearer ${token}`
    requestTokens.set(config, token)
  }
  return config
})
async function request<T>(config: AxiosRequestConfig): Promise<T> {
  const controller = config.method === 'GET' && config.url !== '/api/user/profile' ? new AbortController() : undefined
  if (controller) { pendingReads.add(controller); config.signal = controller.signal }
  try {
    const response = await client.request(config)
    if (config.responseType === 'blob') return response.data as T
    const body = response.data
    if (!body || typeof body.code !== 'number') throw new ApiError('服务器响应格式异常', -1, response.status)
    if (body.code !== 0) throw new ApiError(body.message || '操作失败', body.code, response.status)
    return body.data as T
  } catch (error) {
    if (axios.isCancel(error)) throw new ApiError('请求已取消', -2, 0)
    if (error instanceof ApiError) throw error
    if (!axios.isAxiosError(error)) throw error
    let body = error.response?.data
    if (body instanceof Blob) {
      try { body = JSON.parse(await body.text()) } catch { body = undefined }
    }
    const status = error.response?.status ?? 0
    const code = body?.code ?? -1
    const requestToken = error.config && requestTokens.get(error.config)
    if (requestToken && getSessionToken() === requestToken && isSessionFailure(status, code, config.url ?? '')) {
      removeSessionToken()
      window.dispatchEvent(new CustomEvent('session-expired', { detail: { token: requestToken } }))
    }
    throw new ApiError(body?.message || (status === 0 ? '无法连接服务，请检查网络后重试' : `请求失败（${status}）`), code, status)
  } finally {
    if (controller) pendingReads.delete(controller)
  }
}
export const api = {
  get: <T>(url: string, params?: Record<string, unknown>) => request<T>({ method: 'GET', url, params }),
  post: <T = null>(url: string, data?: unknown) => request<T>({ method: 'POST', url, data }),
  postWithToken: <T = null>(url: string, data: unknown, token: string) => request<T>({ method: 'POST', url, data, headers: { Authorization: `Bearer ${token}` } }),
  put: <T = null>(url: string, data?: unknown) => request<T>({ method: 'PUT', url, data }),
  delete: <T = null>(url: string) => request<T>({ method: 'DELETE', url }),
  blob: (url: string, params?: Record<string, unknown>) => request<Blob>({ method: 'GET', url, params, responseType: 'blob' }),
}
