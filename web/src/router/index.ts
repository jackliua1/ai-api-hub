import { createRouter, createWebHistory } from 'vue-router'
import { getSessionToken, cancelPendingReads } from '@/api/http'
import { useAuthStore } from '@/stores/auth'
import { adminRedirect, homePathForRole } from './navigation'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/login', component: () => import('@/views/LoginView.vue'), meta: { title: '登录' } },
    { path: '/register', component: () => import('@/views/RegisterView.vue'), meta: { title: '注册' } },
    {
      path: '/', component: () => import('@/layouts/UserLayout.vue'), redirect: '/console',
      children: [
        { path: 'console', component: () => import('@/views/user/ConsoleView.vue'), meta: { title: '控制台', requiresUser: true } },
        { path: 'keys', component: () => import('@/views/user/KeysView.vue'), meta: { title: 'API 密钥', requiresUser: true } },
        { path: 'usage', component: () => import('@/views/user/UsageView.vue'), meta: { title: '用量统计', requiresUser: true } },
        { path: 'prices', component: () => import('@/views/user/PricesView.vue'), meta: { title: '价格与倍率' } },
        { path: 'orders', component: () => import('@/views/user/OrdersView.vue'), meta: { title: '充值订单', requiresUser: true } },
        { path: 'transactions', component: () => import('@/views/user/TransactionsView.vue'), meta: { title: '资金流水', requiresUser: true } },
        { path: 'announcements', component: () => import('@/views/user/AnnouncementsView.vue'), meta: { title: '公告' } },
        { path: 'docs', component: () => import('@/views/user/DocsView.vue'), meta: { title: '接入文档' } },
        { path: 'profile', component: () => import('@/views/user/ProfileView.vue'), meta: { title: '账户设置', requiresUser: true } },
      ],
    },
    { path: '/admin', component: () => import('@/layouts/AdminLayout.vue'), meta: { admin: true }, redirect: '/admin/overview', children: [
      { path: 'overview', component: () => import('@/views/insights/DashboardView.vue'), meta: { title: '经营概览' } },
      { path: 'providers', component: () => import('@/views/supply/ProvidersView.vue'), meta: { title: '供应商' } },
      { path: 'channels', component: () => import('@/views/supply/ChannelsView.vue'), meta: { title: '渠道与映射' } },
      { path: 'models', component: () => import('@/views/supply/ModelsView.vue'), meta: { title: '平台模型' } },
      { path: 'pricing', component: () => import('@/views/supply/PricingView.vue'), meta: { title: '定价与倍率' } },
      { path: 'users', component: () => import('@/views/operations/UsersView.vue'), meta: { title: '用户管理' } },
      { path: 'invites', component: () => import('@/views/operations/InvitesView.vue'), meta: { title: '邀请码' } },
      { path: 'orders', component: () => import('@/views/operations/OrdersView.vue'), meta: { title: '充值审核' } },
      { path: 'settlements', component: () => import('@/views/operations/SettlementsView.vue'), meta: { title: '结算处理' } },
      { path: 'requests', component: () => import('@/views/insights/RequestsView.vue'), meta: { title: '调用检索' } },
      { path: 'reports', component: () => import('@/views/insights/ReportsView.vue'), meta: { title: '经营报表' } },
      { path: 'audit', component: () => import('@/views/insights/AuditLogsView.vue'), meta: { title: '操作审计' } },
      { path: 'alerts', component: () => import('@/views/insights/AlertsView.vue'), meta: { title: '告警' } },
      { path: 'announcements', component: () => import('@/views/system/AnnouncementsView.vue'), meta: { title: '公告管理' } },
      { path: 'settings', component: () => import('@/views/system/SettingsView.vue'), meta: { title: '平台设置' } },
      { path: 'account', component: () => import('@/views/system/AccountView.vue'), meta: { title: '账户安全' } },
    ] },
    { path: '/:pathMatch(.*)*', component: () => import('@/views/NotFoundView.vue'), meta: { title: '页面不存在' } },
  ],
})

router.beforeEach(async to => {
  cancelPendingReads()
  const auth = useAuthStore()
  const isAuthPage = to.path === '/login' || to.path === '/register'
  const shouldRestore = Boolean(to.meta.admin || to.meta.requiresUser || isAuthPage || to.path === '/' || getSessionToken())
  if (shouldRestore && !auth.initialized) {
    try {
      await auth.restore()
    } catch {
      if (!isAuthPage && (to.meta.admin || to.meta.requiresUser || to.path === '/')) {
        return { path: '/login', query: { unavailable: '1', redirect: to.fullPath } }
      }
    }
  }

  const role = auth.user?.role
  if (to.meta.admin && role !== 'admin') {
    if (role === 'user') return '/console'
    return { path: '/login', query: { redirect: adminRedirect(to.fullPath) } }
  }
  if (to.meta.requiresUser && role !== 'user') {
    if (role === 'admin') return '/admin/overview'
    return { path: '/login', query: { redirect: to.fullPath } }
  }
  if (isAuthPage && (role === 'admin' || role === 'user')) return homePathForRole(role)
  if (to.path === '/') return homePathForRole(role)
})

router.afterEach(to => { document.title = `${String(to.meta.title || 'AI API Hub')} · AI API Hub` })
export default router
