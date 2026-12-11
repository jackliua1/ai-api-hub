const adminPaths = new Set([
  '/admin/overview', '/admin/providers', '/admin/channels', '/admin/models', '/admin/pricing',
  '/admin/users', '/admin/invites', '/admin/orders', '/admin/settlements', '/admin/requests',
  '/admin/reports', '/admin/audit', '/admin/announcements', '/admin/settings', '/admin/account',
])
const userPaths = new Set([
  '/console', '/keys', '/usage', '/prices', '/orders', '/transactions', '/announcements', '/docs', '/profile',
])
const sameSiteBase = 'https://ai-api-hub.invalid'

function safePath(value: unknown, allowed: Set<string>) {
  if (typeof value !== 'string' || !value.startsWith('/') || value.startsWith('//') || /[\\\u0000-\u001f]/.test(value)) return null
  try {
    const parsed = new URL(value, sameSiteBase)
    if (parsed.origin !== sameSiteBase || !allowed.has(parsed.pathname)) return null
    return `${parsed.pathname}${parsed.search}${parsed.hash}`
  } catch {
    return null
  }
}

export function adminRedirect(value: unknown) {
  return safePath(value, adminPaths) ?? '/admin/overview'
}

export function userRedirect(value: unknown) {
  return safePath(value, userPaths) ?? '/console'
}

export function homePathForRole(role: string | null | undefined) {
  return role === 'admin' ? '/admin/overview' : role === 'user' ? '/console' : '/login'
}

export function isUserRoute(value: unknown) {
  return safePath(value, userPaths) !== null
}

export function isAdminRoute(value: unknown) {
  return safePath(value, adminPaths) !== null || value === '/admin'
}
