<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { CopyDocument, Refresh } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import type { PublicPrice } from '@/api/types'
import { publicApi } from '@/api/public'
import ErrorState from '@/components/ErrorState.vue'
import PageHeader from '@/components/PageHeader.vue'
import { errorMessage, formatMoney } from '@/utils/format'

const language = ref<'python' | 'node' | 'curl'>('python')
const exampleMode = ref<'request' | 'errors'>('request')
const streaming = ref(false)
const selectedModel = ref('')
const models = ref<PublicPrice[]>([]), loading = ref(false), error = ref('')
const baseUrl = computed(() => `${window.location.origin}/v1`)
const modelName = computed(() => selectedModel.value || 'YOUR_MODEL')
const snippets = computed<Record<'python' | 'node' | 'curl', string>>(() => {
  const url = baseUrl.value
  const model = modelName.value
  const stream = streaming.value
  return {
    python: stream
      ? `from openai import OpenAI\n\nclient = OpenAI(\n    base_url=${JSON.stringify(url)},\n    api_key="YOUR_API_KEY",\n)\n\nstream = client.chat.completions.create(\n    model=${JSON.stringify(model)},\n    messages=[{"role": "user", "content": "你好"}],\n    stream=True,\n)\nfor chunk in stream:\n    text = chunk.choices[0].delta.content or ""\n    print(text, end="", flush=True)\n`
      : `from openai import OpenAI\n\nclient = OpenAI(\n    base_url=${JSON.stringify(url)},\n    api_key="YOUR_API_KEY",\n)\n\nresponse = client.chat.completions.create(\n    model=${JSON.stringify(model)},\n    messages=[{"role": "user", "content": "你好"}],\n    stream=False,\n)\nprint(response.choices[0].message.content)\n`,
    node: stream
      ? `import OpenAI from "openai";\n\nconst client = new OpenAI({\n  baseURL: ${JSON.stringify(url)},\n  apiKey: "YOUR_API_KEY",\n});\n\nconst stream = await client.chat.completions.create({\n  model: ${JSON.stringify(model)},\n  messages: [{ role: "user", content: "你好" }],\n  stream: true,\n});\nfor await (const chunk of stream) {\n  process.stdout.write(chunk.choices[0]?.delta?.content ?? "");\n}\n`
      : `import OpenAI from "openai";\n\nconst client = new OpenAI({\n  baseURL: ${JSON.stringify(url)},\n  apiKey: "YOUR_API_KEY",\n});\n\nconst response = await client.chat.completions.create({\n  model: ${JSON.stringify(model)},\n  messages: [{ role: "user", content: "你好" }],\n  stream: false,\n});\nconsole.log(response.choices[0].message.content);\n`,
    curl: `curl ${JSON.stringify(`${url}/chat/completions`)}${stream ? ' \\\n  -N' : ''} \\\n  -H "Authorization: Bearer YOUR_API_KEY" \\\n  -H "Content-Type: application/json" \\\n  -d '{\n    "model": ${JSON.stringify(model)},\n    "messages": [{"role": "user", "content": "你好"}],\n    "stream": ${stream}\n  }'\n`,
  }
})
const errorReference = `常见错误：\n401  API Key 无效、已吊销或已过期；检查密钥状态。\n402  账户余额不足；前往充值并确认可用余额。\n403  当前 API Key 不允许调用该模型；检查模型白名单。\n429  请求限流或当日限额已用尽；降低并发或稍后重试。\n502  上游暂时不可用或本次请求失败；检查模型状态后重试。\n`
const visibleCode = computed(() => exampleMode.value === 'errors' ? errorReference : snippets.value[language.value])
let active = true, generation = 0

async function loadModels() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const result = await publicApi.prices()
    if (!active || current !== generation) return
    models.value = result.items.filter(row => row.status === 'on').slice(0, 100)
    if (!models.value.some(row => row.model === selectedModel.value)) selectedModel.value = models.value[0]?.model || ''
  } catch (cause) {
    if (active && current === generation) error.value = errorMessage(cause)
  } finally {
    if (active && current === generation) loading.value = false
  }
}
async function copyText(value: string) {
  try {
    if (navigator.clipboard?.writeText) await navigator.clipboard.writeText(value)
    else {
      const textarea = document.createElement('textarea')
      textarea.value = value
      textarea.setAttribute('readonly', '')
      textarea.style.position = 'fixed'
      textarea.style.opacity = '0'
      document.body.append(textarea)
      textarea.select()
      const copied = document.execCommand('copy')
      textarea.remove()
      if (!copied) throw new Error('浏览器不支持复制，请手动选择文本')
    }
    if (active) ElMessage.success('已复制到剪贴板')
  } catch (cause) {
    if (active) ElMessage.error(errorMessage(cause))
  }
}
onMounted(loadModels)
onBeforeUnmount(() => { active = false; generation++ })
</script>

<template>
  <div class="page-stack docs-page">
    <PageHeader title="快速开始" description="使用与 OpenAI SDK 兼容的 Chat Completions 接口，三步完成接入">
      <el-button :icon="Refresh" :loading="loading" @click="loadModels">刷新可用模型</el-button>
    </PageHeader>

    <div class="docs-grid">
      <div class="docs-main-column">
        <section class="panel endpoint-panel">
          <div class="panel-heading"><div><h2>1 · 接入点</h2><p class="muted">当前站点同源 API 地址</p></div></div>
          <label class="copy-field"><span>Base URL</span><div><el-input :model-value="baseUrl" readonly aria-label="Base URL" /><el-button :icon="CopyDocument" @click="copyText(baseUrl)">复制</el-button></div></label>
          <label class="copy-field"><span>API Key</span><div><el-input model-value="YOUR_API_KEY" readonly aria-label="API Key 占位符" /><el-button :icon="CopyDocument" @click="copyText('YOUR_API_KEY')">复制占位符</el-button></div><small>请在密钥页签发自己的 API Key；本页不会读取或展示完整密钥。</small></label>
          <label class="model-select"><span>示例模型</span><el-select v-model="selectedModel" :loading="loading" placeholder="请先查看价格页获取可用模型" :disabled="!models.length"><el-option v-for="model in models" :key="model.model" :label="model.model" :value="model.model" /></el-select></label>
        </section>

        <section class="panel code-panel">
          <div class="panel-heading code-heading"><div><h2>2 · 调用示例</h2><p class="muted">Python、Node.js 和 cURL；流式与非流式均可切换</p></div><el-button :icon="CopyDocument" @click="copyText(visibleCode)">复制当前内容</el-button></div>
          <div class="code-controls">
            <el-radio-group v-model="exampleMode" aria-label="示例类别"><el-radio-button label="request">请求示例</el-radio-button><el-radio-button label="errors">错误说明</el-radio-button></el-radio-group>
            <template v-if="exampleMode === 'request'">
              <el-radio-group v-model="language" aria-label="编程语言"><el-radio-button label="python">Python</el-radio-button><el-radio-button label="node">Node.js</el-radio-button><el-radio-button label="curl">cURL</el-radio-button></el-radio-group>
              <el-switch v-model="streaming" active-text="流式" inactive-text="非流式" aria-label="切换流式调用" />
            </template>
          </div>
          <pre class="code-sample" tabindex="0"><code>{{ visibleCode }}</code></pre>
          <p v-if="exampleMode === 'request'" class="muted code-footnote">示例使用占位符 YOUR_API_KEY。流式响应为 Server-Sent Events；请不要将实际密钥提交到代码仓库或公开页面。</p>
          <div v-else class="error-table-wrap"><table class="error-table"><tbody><tr><th>401</th><td>密钥无效、已吊销或过期</td></tr><tr><th>402</th><td>余额不足，请充值</td></tr><tr><th>403</th><td>模型不在该密钥的白名单内</td></tr><tr><th>429</th><td>限流或日限额已用尽；按 Retry-After 稍后重试</td></tr><tr><th>502</th><td>上游暂不可用或本次请求失败；可检查模型状态后重试</td></tr></tbody></table></div>
        </section>
      </div>

      <aside class="docs-side-column">
        <section class="panel model-panel" aria-label="可用模型与价格" :aria-busy="loading">
          <div class="panel-heading"><div><h2>可用模型</h2><p class="muted">输入 / 输出 · 元 / 百万 tokens</p></div></div>
          <ErrorState v-if="error" :message="error" @retry="loadModels" />
          <div v-else-if="loading && !models.length" class="panel-placeholder" role="status">正在读取公开价格…</div>
          <el-empty v-else-if="!models.length" description="暂无在售模型" :image-size="70" />
          <el-table v-else :data="models" size="small" row-key="model" empty-text="暂无在售模型">
            <el-table-column prop="model" label="模型" min-width="130" />
            <el-table-column label="输入 / 输出" min-width="145" align="right"><template #default="{ row }">{{ formatMoney(row.input_sale) }} / {{ formatMoney(row.output_sale) }}</template></el-table-column>
          </el-table>
          <RouterLink to="/prices" class="prices-link">查看完整价格与 UTC 时段规则 →</RouterLink>
        </section>
        <section class="panel key-guidance">
          <div class="panel-heading"><div><h2>3 · Key 使用与限额</h2><p class="muted">保护密钥并按应用分别管理</p></div></div>
          <ul><li>每个应用建议使用独立 API Key，便于分别设置速率、并发和日消费限额。</li><li>可为 Key 配置模型白名单、来源 IP 白名单及过期时间。</li><li>超限通常返回 <code>429</code>；余额不足返回 <code>402</code>。</li><li>密钥丢失后请吊销并重新签发；已吊销密钥无法恢复。</li></ul>
          <RouterLink to="/keys"><el-button type="primary" plain>前往密钥管理</el-button></RouterLink>
        </section>
        <section class="panel error-guide">
          <div class="panel-heading"><div><h2>错误码速查</h2><p class="muted">单击“错误说明”可复制完整参考</p></div></div>
          <el-button @click="exampleMode = 'errors'; void copyText(errorReference)">复制错误码说明</el-button>
        </section>
      </aside>
    </div>
  </div>
</template>

<style scoped>
.docs-page { gap: 20px; }.docs-grid { display: grid; grid-template-columns: minmax(0, 1.7fr) minmax(300px, 1fr); align-items: start; gap: 20px; }.docs-main-column, .docs-side-column { display: grid; align-content: start; gap: 20px; min-width: 0; }.panel-heading p { margin: 5px 0 0; }.copy-field, .model-select { display: grid; gap: 7px; margin-top: 16px; color: var(--muted); font-size: 11px; }.copy-field > div { display: flex; gap: 8px; }.copy-field .el-input { min-width: 0; }.copy-field small { color: var(--muted); font-size: 10px; }.model-select .el-select { max-width: 320px; }.code-heading { align-items: flex-start; }.code-controls { display: flex; align-items: center; flex-wrap: wrap; gap: 12px; padding: 0 0 14px; border-bottom: 1px solid var(--line); }.code-sample { min-height: 250px; max-height: 540px; overflow: auto; margin: 16px 0 0; padding: 18px; border: 1px solid var(--line); border-radius: 8px; background: var(--surface-soft); color: var(--text-primary); font: 12px/1.8 Consolas, 'Cascadia Code', monospace; white-space: pre; }.code-footnote, .panel-placeholder { margin: 12px 0 0; font-size: 11px; line-height: 1.65; }.panel-placeholder { text-align: center; padding: 32px 12px; }.error-table-wrap { overflow-x: auto; margin-top: 14px; }.error-table { width: 100%; border-collapse: collapse; font-size: 12px; }.error-table th, .error-table td { border-bottom: 1px solid var(--line); padding: 10px 8px; text-align: left; }.error-table th { width: 60px; color: var(--accent-soft); font-family: Consolas, monospace; }.error-table td { color: var(--text-regular); }.prices-link { display: block; padding: 14px 18px 4px; font-size: 11px; }.key-guidance ul { margin: 0 0 16px; padding-left: 20px; color: var(--text-regular); font-size: 12px; line-height: 1.9; }.key-guidance li + li { margin-top: 7px; }.key-guidance code { padding: 1px 4px; border-radius: 3px; background: var(--surface-muted); font: 11px Consolas, monospace; }.error-guide { display: flex; flex-direction: column; align-items: flex-start; gap: 12px; }
@media (max-width: 1000px) { .docs-grid { grid-template-columns: 1fr; }.docs-side-column { grid-template-columns: repeat(2, minmax(0, 1fr)); }.model-panel { grid-column: 1 / -1; } }
@media (max-width: 680px) { .docs-side-column { grid-template-columns: 1fr; }.model-panel { grid-column: auto; }.code-heading { flex-direction: column; }.copy-field > div { align-items: stretch; }.copy-field :deep(.el-button) { flex-shrink: 0; } }
</style>
