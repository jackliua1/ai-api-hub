import { describe, expect, it } from 'vitest'
import type { UserUsageRow } from '@/api/types'
import { padUtcDailyUsage, pricePerMillionTokens, sortUsageRows, successRate, sumUsage, utcDays, usageGroupLabel } from './user-metrics'

const row = (values: Partial<UserUsageRow>): UserUsageRow => ({
  calls: 0, failed_calls: 0, prompt_tokens: 0, completion_tokens: 0, total_tokens: 0, cost: 0, ...values,
})

describe('UTC user metrics', () => {
  it('builds consecutive UTC days across month and year boundaries', () => {
    expect(utcDays('7d', new Date('2026-01-01T00:15:00+14:00'))).toEqual([
      '2025-12-25', '2025-12-26', '2025-12-27', '2025-12-28', '2025-12-29', '2025-12-30', '2025-12-31',
    ])
  })

  it('sorts daily records and fills only missing days with zero aggregates', () => {
    const rows = [row({ date: '2026-02-03', calls: 3, failed_calls: 1, cost: 1.2 }), row({ date: '2026-02-01', calls: 1, cost: 0.2 })]
    const padded = padUtcDailyUsage(rows, '7d', new Date('2026-02-03T22:00:00Z'))
    expect(padded.map(item => item.date)).toEqual(['2026-01-28', '2026-01-29', '2026-01-30', '2026-01-31', '2026-02-01', '2026-02-02', '2026-02-03'])
    expect(padded[4]).toMatchObject({ calls: 1, cost: 0.2 })
    expect(padded[5]).toMatchObject({ calls: 0, failed_calls: 0, total_tokens: 0, cost: 0 })
    expect(padded[6]).toMatchObject({ calls: 3, failed_calls: 1, cost: 1.2 })
  })

  it('keeps missing or zero-call success rates unknown instead of assuming success', () => {
    expect(successRate(0, 0)).toBeNull()
    expect(successRate(4, null)).toBeNull()
    expect(successRate(null, 0)).toBeNull()
    expect(successRate(4, 1)).toBe(75)
    expect(successRate(4, 7)).toBe(0)
  })

  it('labels and sorts grouped dimensions without inventing names', () => {
    const rows = [row({ model: 'b', cost: 1 }), row({ model: 'a', cost: 3 })]
    expect(sortUsageRows(rows, 'model').map(item => item.model)).toEqual(['a', 'b'])
    expect(usageGroupLabel(row({ api_key_id: 9, key_prefix: 'sk-ab' }), 'key')).toBe('sk-ab')
    expect(usageGroupLabel(row({}), 'model')).toBe('未知模型')
  })

  it('does not turn empty metrics into zero and handles free prices safely', () => {
    expect(sumUsage([], 'cost')).toBeNull()
    expect(sumUsage([row({ cost: 0 }), row({ cost: 1.25 })], 'cost')).toBe(1.25)
    expect(pricePerMillionTokens(0)).toBeNull()
    expect(pricePerMillionTokens(null)).toBeNull()
    expect(pricePerMillionTokens(4)).toBe(0.25)
  })
})
