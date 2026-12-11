// Admin sidebar menu (workspace groups → routes). navigation.ts now only
// owns role/redirect helpers shared with the user portal, so the admin menu
// data lives here; AdminLayout renders it via the icons map.
export interface AdminNavItem { path: string; title: string; icon: string }
export interface AdminNavGroup { label: string; items: AdminNavItem[] }

export const adminNavigation: AdminNavGroup[] = [
  { label: '工作台', items: [
    { path: '/admin/overview', title: '经营概览', icon: 'DataBoard' },
  ] },
  { label: '资源供给', items: [
    { path: '/admin/providers', title: '供应商', icon: 'OfficeBuilding' },
    { path: '/admin/channels', title: '渠道与映射', icon: 'Connection' },
    { path: '/admin/models', title: '平台模型', icon: 'Box' },
    { path: '/admin/pricing', title: '定价与倍率', icon: 'PriceTag' },
  ] },
  { label: '客户与财务', items: [
    { path: '/admin/users', title: '用户管理', icon: 'User' },
    { path: '/admin/invites', title: '邀请码', icon: 'Ticket' },
    { path: '/admin/orders', title: '充值审核', icon: 'Wallet' },
    { path: '/admin/settlements', title: '结算处理', icon: 'Coin' },
  ] },
  { label: '数据与审计', items: [
    { path: '/admin/requests', title: '调用检索', icon: 'Search' },
    { path: '/admin/reports', title: '经营报表', icon: 'TrendCharts' },
    { path: '/admin/audit', title: '操作审计', icon: 'Document' },
    { path: '/admin/alerts', title: '告警', icon: 'Warning' },
  ] },
  { label: '平台管理', items: [
    { path: '/admin/announcements', title: '公告管理', icon: 'Bell' },
    { path: '/admin/settings', title: '平台设置', icon: 'Setting' },
    { path: '/admin/account', title: '账户安全', icon: 'Lock' },
  ] },
]
