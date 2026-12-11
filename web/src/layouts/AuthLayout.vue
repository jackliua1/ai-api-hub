<script setup lang="ts">
import { Connection, Key, Wallet } from '@element-plus/icons-vue'
import ThemePicker from '@/components/ThemePicker.vue'
import '@/styles/user.css'

defineProps<{ title?: string; subtitle?: string; eyebrow?: string }>()
</script>

<template>
  <div class="auth-shell">
    <header class="auth-header">
      <RouterLink to="/" class="user-brand" aria-label="AI API Hub 首页">
        <span class="brand-symbol">A<span>H</span></span><span class="user-brand-copy">AI API HUB<small>开发者工作台</small></span>
      </RouterLink>
      <div class="auth-header-links"><RouterLink to="/prices">模型价格</RouterLink><RouterLink to="/docs">接入文档</RouterLink><ThemePicker /></div>
    </header>
    <main class="auth-main">
      <section class="auth-story" aria-label="平台介绍">
        <span class="auth-kicker">ONE GATEWAY. MORE POSSIBILITIES.</span>
        <h2>连接模型，<br>专注你的<span>下一次创造。</span></h2>
        <p class="auth-intro">用熟悉的 OpenAI SDK 接入 AI 模型，在一个工作台管理密钥、用量与余额。</p>
        <div class="auth-features">
          <div><span class="auth-feature-icon"><el-icon><Connection /></el-icon></span><p><strong>统一 API 入口</strong><small>调整接入地址，开始调用所需模型。</small></p></div>
          <div><span class="auth-feature-icon"><el-icon><Key /></el-icon></span><p><strong>密钥与用量，自主管理</strong><small>为不同应用设置密钥、限额和访问范围。</small></p></div>
          <div><span class="auth-feature-icon"><el-icon><Wallet /></el-icon></span><p><strong>按量计费，明细可查</strong><small>查看模型价格、每次请求与余额变化。</small></p></div>
        </div>
        <div class="auth-code" aria-label="OpenAI SDK 接入示例"><span>从你的第一行代码开始</span><pre><code><span class="auth-code-muted">client = OpenAI(</span>
  base_url=<span class="auth-code-value">"平台地址/v1"</span>,
  api_key=<span class="auth-code-value">"你的 API Key"</span>
<span class="auth-code-muted">)</span></code></pre></div>
      </section>
      <section class="auth-card">
        <div v-if="title" class="auth-card-heading"><span class="eyebrow">{{ eyebrow || 'WELCOME TO AI API HUB' }}</span><h1>{{ title }}</h1><p v-if="subtitle">{{ subtitle }}</p></div>
        <slot />
        <div v-if="$slots.footer" class="auth-card-footer"><slot name="footer" /></div>
      </section>
    </main>
    <footer class="auth-footer"><span>AI API HUB · 为你的应用连接 AI 能力</span><div><RouterLink to="/announcements">平台公告</RouterLink><RouterLink to="/docs">接入帮助</RouterLink></div></footer>
  </div>
</template>
