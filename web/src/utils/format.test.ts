import { describe, expect, it } from 'vitest'
import { isSessionFailure } from '@/api/http'
import { adminRedirect } from '@/router/navigation'
import { formatMoney } from './format'

describe('authentication boundaries', () => {
  it('does not interpret incorrect login or old password as session expiry', () => {
    expect(isSessionFailure(401, 40100, '/api/auth/login')).toBe(false)
    expect(isSessionFailure(401, 40100, '/api/user/password')).toBe(false)
    expect(isSessionFailure(401, 40100, '/api/admin/users')).toBe(true)
    expect(isSessionFailure(403, 40301, '/api/admin/users')).toBe(false)
  })
  it('only accepts redirects into the admin application', () => {
    expect(adminRedirect('/admin/users?page=2')).toBe('/admin/users?page=2')
    for (const value of ['https://example.com', '//example.com', '/admin-other', '/login', ['admin'], undefined]) {
      expect(adminRedirect(value)).toBe('/admin/overview')
    }
  })
})
describe('billing amounts', () => {
  it('preserves sub-cent amounts and distinguishes missing data from zero', () => {
    expect(formatMoney(0.000001)).toBe('0.000001')
    expect(formatMoney(-1.123456)).toBe('-1.123456')
    expect(formatMoney(0)).toBe('0.000000')
    expect(formatMoney(null)).toBe('—')
    expect(formatMoney(Number.NaN)).toBe('—')
  })
})
