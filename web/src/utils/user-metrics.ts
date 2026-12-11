import type { UserUsageRow } from '@/api/types'

export type UsageGroup = 'day' | 'model' | 'key'
// 'all' = 全部时间（不传 range 参数）；按日补零只对固定窗口范围有意义。
export type UsageRange = '7d' | '30d' | 'all'
export type BoundedUsageRange = Exclude<UsageRange, 'all'>

const usageMetrics = ['calls', 'failed_calls', 'prompt_tokens', 'completion_tokens', 'total_tokens', 'cost'] as const

function utcDay(value: Date): string {
  return `${value.getUTCFullYear()}-${String(value.getUTCMonth() + 1).padStart(2, '0')}-${String(value.getUTCDate()).padStart(2, '0')}`
}

function parseUtcDay(value: string): Date | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value)
  if (!match) return null
  const [year, month, day] = match.slice(1).map(Number)
  const result = new Date(Date.UTC(year, month - 1, day))
  return result.getUTCFullYear() === year && result.getUTCMonth() === month - 1 && result.getUTCDate() === day ? result : null
}

export function utcDays(range: BoundedUsageRange, now = new Date()): string[] {
  const end = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate()))
  const count = range === '7d' ? 7 : 30
  return Array.from({ length: count }, (_, index) => {
    const day = new Date(end)
    day.setUTCDate(end.getUTCDate() - (count - index - 1))
    return utcDay(day)
  })
}

/** Pad absent UTC calendar days with zeros and keep the display in ascending date order. */
export function padUtcDailyUsage(rows: readonly UserUsageRow[], range: BoundedUsageRange, now = new Date()): UserUsageRow[] {
  const byDate = new Map<string, UserUsageRow>()
  for (const row of rows) {
    const date = typeof row.date === 'string' ? row.date : ''
    if (parseUtcDay(date)) byDate.set(date, row)
  }
  return utcDays(range, now).map(date => byDate.get(date) ?? {
    date,
    calls: 0,
    failed_calls: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    total_tokens: 0,
    cost: 0,
  } as UserUsageRow)
}

/** Return null when the source metrics are missing or there were no calls. */
export function successRate(calls: number | null | undefined, failedCalls: number | null | undefined): number | null {
  if (calls == null || failedCalls == null || !Number.isFinite(calls) || !Number.isFinite(failedCalls) || calls <= 0) return null
  return Math.max(0, Math.min(100, ((calls - failedCalls) / calls) * 100))
}

export function usageGroupLabel(row: UserUsageRow, group: UsageGroup): string {
  if (group === 'day') return row.date || '—'
  if (group === 'model') return row.model || '未知模型'
  return row.key_name || row.key_prefix || (row.api_key_id == null ? '未关联密钥' : `Key #${row.api_key_id}`)
}

export function sortUsageRows(rows: readonly UserUsageRow[], group: UsageGroup): UserUsageRow[] {
  return [...rows].sort((left, right) => {
    if (group === 'day') return (left.date || '').localeCompare(right.date || '')
    const spendDifference = (right.cost ?? 0) - (left.cost ?? 0)
    return spendDifference || usageGroupLabel(left, group).localeCompare(usageGroupLabel(right, group), 'zh-CN')
  })
}

export function sumUsage(rows: readonly UserUsageRow[], key: typeof usageMetrics[number]): number | null {
  if (rows.length === 0 || rows.some(row => row[key] == null || !Number.isFinite(row[key]))) return null
  return rows.reduce((total, row) => total + Number(row[key]), 0)
}

export function pricePerMillionTokens(price: number | null | undefined): number | null {
  if (price == null || !Number.isFinite(price) || price <= 0) return null
  return 1 / price
}
