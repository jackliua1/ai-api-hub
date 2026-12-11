import { api, type Page } from './http'

export interface Metrics {
  calls: number; failed_calls: number; prompt_tokens: number; completion_tokens: number
  total_tokens: number; cost: number; upstream_cost: number; profit: number
}
export interface Overview extends Metrics { open_alerts: number; failed_settlements: number; pending_orders: number }
export interface UsageRow extends Metrics {
  date?: string; model?: string; user_id?: number; username?: string; provider_id?: number; provider_name?: string
  channel_id?: number; channel_name?: string; api_key_id?: number; key_prefix?: string; key_name?: string
}
export type Dimension = 'model' | 'user' | 'channel' | 'provider' | 'key'
export interface RequestRow {
  request_id: string; created_at: string; model: string; upstream_model: string | null
  user_id: number; username: string; api_key_id: number | null; key_name: string | null; key_prefix: string | null
  provider_id: number | null; provider_name: string | null; channel_id: number | null; channel_name: string | null
  prompt_tokens: number; completion_tokens: number; total_tokens: number; price_multiplier: number; rule_label: string | null
  cost: number; upstream_cost: number; profit: number; status: string; settlement: string | null
  retry_count: number; latency_ms: number; usage_source: string; stream: boolean
  finish_reason: string | null; client_ip: string | null; error_msg: string | null; attempts: unknown; price_snapshot: unknown
}
export interface AuditRow {
  id: number; admin_id: number; admin_name: string; action: string; target_type: string | null
  target_id: number | null; detail: unknown; ip: string | null; created_at: string
}
// 告警行（后端 contract.Alert）：source_id 可空；open 告警的 resolved_at 为 null。
export type AlertStatus = 'open' | 'resolved' | 'all'
export type AlertLevel = 'info' | 'warning' | 'critical'
// sort 白名单 = 后端 alertSortKeys：created_at / level / resolved_at。
export type AlertSortKey = 'created_at' | 'level' | 'resolved_at'
export interface AlertRow {
  id: number; level: AlertLevel; source_type: string; source_id: number | null
  message: string; status: 'open' | 'resolved'
  last_seen_at: string; created_at: string; resolved_at: string | null
}
export interface AlertListParams {
  page?: number; page_size?: number
  status?: AlertStatus
  level?: AlertLevel | ''
  q?: string
  sort?: AlertSortKey
  order?: 'asc' | 'desc'
}
export const insightsApi = {
  overview: (date: string) => api.get<Overview>('/api/admin/stats/overview', { date }),
  trend: (params: Record<string, unknown>) => api.get<Page<UsageRow>>('/api/admin/stats/trend', params),
  report: (dimension: Dimension, params: Record<string, unknown>) => api.get<Page<UsageRow>>(`/api/admin/stats/by-${dimension}`, params),
  export: (date: string) => api.blob('/api/admin/stats/export', { date }),
  requests: (params: Record<string, unknown>) => api.get<Page<RequestRow>>('/api/admin/requests', params),
  audit: (params: Record<string, unknown>) => api.get<Page<AuditRow>>('/api/admin/audit-logs', params),
  alerts: (params: AlertListParams) => api.get<Page<AlertRow>>('/api/admin/alerts', { ...params }),
  // 手动 resolve（后端 handler 挂在 operations 域，但告警资源的前端模型都在这里）。
  // 幂等：对已 resolve 的告警重复调用同样返回 200。
  resolveAlert: (id: number) => api.post<null>(`/api/admin/alerts/${id}/resolve`),
}
export function dimensionLabel(row: UsageRow, dimension: Dimension) {
  if (dimension === 'model') return row.model || '未知模型'
  if (dimension === 'user') return row.username || `用户 #${row.user_id ?? '—'}`
  if (dimension === 'channel') return row.channel_name || `渠道 #${row.channel_id ?? '—'}`
  if (dimension === 'provider') return row.provider_name || `供应商 #${row.provider_id ?? '—'}`
  return row.key_name ? `${row.key_name} · ${row.key_prefix || '—'}` : row.key_prefix || `Key #${row.api_key_id ?? '—'}`
}
