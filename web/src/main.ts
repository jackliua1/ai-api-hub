import { createApp } from 'vue'
import { createPinia } from 'pinia'
import ElementPlus from 'element-plus'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import 'element-plus/dist/index.css'
import './styles/main.css'
import App from './App.vue'
import router from './router'
import { useAuthStore } from './stores/auth'
import { useThemeStore } from './stores/theme'

const app = createApp(App)
app.use(createPinia())
useThemeStore().initialize()
app.use(ElementPlus, { locale: zhCn })
app.use(router)
window.addEventListener('session-expired', () => {
  const current = router.currentRoute.value
  const redirect = current.path === '/login' || current.path === '/register' ? undefined : current.fullPath
  useAuthStore().clear()
  if (current.path !== '/login') {
    void router.replace({ path: '/login', query: { expired: '1', ...(redirect ? { redirect } : {}) } })
  }
})
app.mount('#app')
