import { api, type Page } from './http'
import type {
  ApiKey,
  IssuedKey,
  IssueKeyInput,
  Profile,
  UpdateKeyInput,
  UserOrder,
  UserRequestRow,
  UserTransaction,
  UserUsageRow,
} from './types'

export const userApi = {
  profile() {
    return api.get<Profile>('/api/user/profile')
  },
  changePassword(input: { old_password: string; new_password: string }) {
    return api.put<null>('/api/user/password', input)
  },
  keys(params?: Record<string, unknown>) {
    return api.get<Page<ApiKey>>('/api/user/keys', params)
  },
  issueKey(input: IssueKeyInput) {
    return api.post<IssuedKey>('/api/user/keys', input)
  },
  updateKey(id: number, input: UpdateKeyInput) {
    return api.put<null>(`/api/user/keys/${id}`, input)
  },
  revokeKey(id: number) {
    return api.delete<null>(`/api/user/keys/${id}`)
  },
  orders(params?: Record<string, unknown>) {
    return api.get<Page<UserOrder>>('/api/user/orders', params)
  },
  createOrder(input: FormData) {
    return api.post<UserOrder>('/api/user/orders', input)
  },
  cancelOrder(id: number) {
    return api.post<null>(`/api/user/orders/${id}/cancel`)
  },
  usage(params?: Record<string, unknown>) {
    return api.get<Page<UserUsageRow>>('/api/user/usage', params)
  },
  transactions(params?: Record<string, unknown>) {
    return api.get<Page<UserTransaction>>('/api/user/transactions', params)
  },
  requests(params?: Record<string, unknown>) {
    return api.get<Page<UserRequestRow>>('/api/user/requests', params)
  },
  // 'all' = 全部时间：后端 /api/user/export 只接受 7d/30d 或缺省 range，
  // 所以“全部”以不传参数表达。
  exportData(type: 'usage' | 'transactions', range: '7d' | '30d' | 'all') {
    return api.blob('/api/user/export', { type, ...(range !== 'all' ? { range } : {}) })
  },
}
