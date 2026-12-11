import { api, type Page } from '@/api/http'
import type { ApiKey, IssueKeyInput, IssuedKey, UpdateKeyInput, UserTransaction } from '@/api/types'
export type { ApiKey, IssueKeyInput, IssuedKey, UpdateKeyInput, UserTransaction } from '@/api/types'

export interface AdminUser {
  id: number
  username: string
  role: string
  status: string
  balance: number
  email: string | null
  last_login_at: string | null
  created_at: string
  invited_by: number | null
  invited_by_name: string | null
  remark: string | null
  total_spent: number
  today_spend: number
  key_count: number
  signup_source: string
}

export interface AdminInvite {
  id: number
  code: string
  max_uses: number
  used_count: number
  status: string
  created_by_name: string | null
  created_at: string
}

export interface CreateInvitesInput { count: number; max_uses: number }
export interface CreateInvitesResult { codes: string[] }

export interface AdminOrder {
  id: number
  order_no: string
  amount: number
  payment_method: string
  status: string
  proof_image_url: string | null
  contact_remark: string | null
  reject_reason: string | null
  confirmed_at: string | null
  created_at: string
  user_id: number
  username: string
  confirmed_by: number | null
  confirmed_by_name: string | null
}

export interface SettlementRow {
  id: number
  created_at: string
  request_id: string
  user_id: number
  username: string
  model: string
  cost: number
  balance_at_settlement: number | null
  error_msg: string | null
  settlement: string
}

export interface CollectResult {
  id: number
  collected: number
  shortfall: number
}

export const operationsApi = {
  users(params?: Record<string, unknown>) {
    return api.get<Page<AdminUser>>('/api/admin/users', params)
  },
  createUser(data: { username: string; password: string; remark?: string; balance?: number }) {
    return api.post<AdminUser>('/api/admin/users', data)
  },
  user(id: number) {
    return api.get<AdminUser>(`/api/admin/users/${id}`)
  },
  updateUser(id: number, data: { status?: string; remark?: string | null; balance_delta?: number; reason?: string }) {
    return api.put<AdminUser>(`/api/admin/users/${id}`, data)
  },
  userTransactions(id: number, params?: Record<string, unknown>) {
    return api.get<Page<UserTransaction>>(`/api/admin/users/${id}/transactions`, params)
  },
  kickUser(id: number) {
    return api.post<null>(`/api/admin/users/${id}/kick`)
  },
  resetPassword(id: number, newPassword: string) {
    return api.post<null>(`/api/admin/users/${id}/reset-password`, { new_password: newPassword })
  },
  userKeys(id: number, params?: Record<string, unknown>) {
    return api.get<Page<ApiKey>>(`/api/admin/users/${id}/keys`, params)
  },
  issueUserKey(id: number, data: IssueKeyInput) {
    return api.post<IssuedKey>(`/api/admin/users/${id}/keys`, data)
  },
  revokeUserKey(userId: number, keyId: number) {
    return api.delete<null>(`/api/admin/users/${userId}/keys/${keyId}`)
  },

  invites(params?: Record<string, unknown>) {
    return api.get<Page<AdminInvite>>('/api/admin/invites', params)
  },
  createInvites(data: CreateInvitesInput) {
    return api.post<CreateInvitesResult>('/api/admin/invites', data)
  },
  updateInvite(id: number, data: { max_uses?: number; status?: string }) {
    return api.put<null>(`/api/admin/invites/${id}`, data)
  },
  deleteInvite(id: number) {
    return api.delete<null>(`/api/admin/invites/${id}`)
  },

  orders(params?: Record<string, unknown>) {
    return api.get<Page<AdminOrder>>('/api/admin/orders', params)
  },
  confirmOrder(id: number) {
    return api.post<AdminOrder>(`/api/admin/orders/${id}/confirm`)
  },
  rejectOrder(id: number, reason: string) {
    return api.post<AdminOrder>(`/api/admin/orders/${id}/reject`, { reason })
  },
  orderProof(id: number) {
    return api.blob(`/api/admin/orders/${id}/proof`)
  },

  settlements(params?: Record<string, unknown>) {
    return api.get<Page<SettlementRow>>('/api/admin/settlements', params)
  },
  collectSettlement(id: number) {
    return api.post<CollectResult>(`/api/admin/settlements/${id}/collect`)
  },
  waiveSettlement(id: number, reason: string) {
    return api.post<null>(`/api/admin/settlements/${id}/waive`, { reason })
  },
}

export function emptyPage<T>(page = 1, pageSize = 20): Page<T> {
  return { items: [], total: 0, page, page_size: pageSize }
}
