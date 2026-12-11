export const userNavigation = [
  { path: '/console', title: '控制台', icon: 'DataBoard', requiresUser: true },
  { path: '/keys', title: 'API 密钥', icon: 'Key', requiresUser: true },
  { path: '/usage', title: '用量统计', icon: 'TrendCharts', requiresUser: true },
  { path: '/prices', title: '价格与倍率', icon: 'PriceTag', requiresUser: false },
  { path: '/orders', title: '充值订单', icon: 'Wallet', requiresUser: true },
  { path: '/transactions', title: '资金流水', icon: 'List', requiresUser: true },
  { path: '/announcements', title: '公告', icon: 'Bell', requiresUser: false },
  { path: '/docs', title: '接入文档', icon: 'Document', requiresUser: false },
  { path: '/profile', title: '账户设置', icon: 'User', requiresUser: true },
] as const
