<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { Refresh } from '@element-plus/icons-vue'
import { systemApi } from '@/api/system'
import { errorMessage } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'

const specs = [
  { key: 'register_mode', label: '用户注册模式', hint: '开放注册需审核；邀请码注册可直接激活。', kind: 'mode', runtime: true },
  { key: 'arrears_block', label: '欠费调用拦截', hint: '存在未处理欠费时，拦截后续模型调用。', kind: 'switch', runtime: true },
  { key: 'key_rate_limit_rpm', label: 'Key 默认每分钟请求数', hint: '正整数，单位：次/分钟', kind: 'int', runtime: true },
  { key: 'key_concurrency', label: 'Key 默认并发数', hint: '正整数', kind: 'int', runtime: true },
  { key: 'login_fail_threshold', label: '登录失败阈值', hint: '正整数，单位：次', kind: 'int', runtime: true },
  { key: 'low_balance_threshold', label: '低余额阈值', hint: '非负金额，单位：元', kind: 'money', runtime: true },
  { key: 'channel_fail_rate_pct', label: '渠道失败率阈值', hint: '正整数，单位：%', kind: 'int', runtime: true },
  { key: 'channel_probe_samples', label: '渠道巡检样本数', hint: '正整数，单位：次', kind: 'int', runtime: true },
  { key: 'nonstream_max_retries', label: '非流式最大尝试参数', hint: '正整数', kind: 'int', runtime: true },
]
const values = reactive<Record<string, string>>({}), original = ref<Record<string, string>>({})
const loading = ref(false), saving = ref(false), loaded = ref(false), error = ref('')
const changed = computed(() => Object.fromEntries(specs.filter(s => values[s.key] !== (original.value[s.key] || '')).map(s => [s.key, (values[s.key] || '').trim()])))
async function load() {
  loading.value = true; error.value = ''
  try {
    const result = await systemApi.settings()
    original.value = result
    for (const s of specs) values[s.key] = result[s.key] || ''
    loaded.value = true
  } catch (cause) { error.value = errorMessage(cause) }
  finally { loading.value = false }
}
async function save() {
  if (saving.value || !loaded.value || !Object.keys(changed.value).length) return
  for (const [key, value] of Object.entries(changed.value)) {
    const spec = specs.find(s => s.key === key)!
    const valid = spec.kind === 'mode' ? ['open', 'invite_only', 'closed'].includes(value)
      : spec.kind === 'switch' ? ['on', 'off'].includes(value)
      : spec.kind === 'int' ? /^[1-9]\d*$/.test(value)
      : /^\d+(?:\.\d{1,6})?$/.test(value) && Number.isFinite(Number(value))
    if (!valid) { ElMessage.error(`请检查“${spec.label}”：${spec.hint}`); return }
  }
  saving.value = true
  try {
    await systemApi.updateSettings(changed.value)
    ElMessage.success('配置已保存'); await load()
  } catch (cause) {
    ElMessage.error(`${errorMessage(cause)}；正在重新核对已保存配置`)
    await load()
  } finally { saving.value = false }
}
onMounted(load)
</script>
<template>
  <div class="page-stack">
    <PageHeader title="平台设置" description="管理注册策略、欠费拦截与平台运行参数"><el-button :icon="Refresh" :loading="loading" :disabled="saving" @click="load">重新读取</el-button><el-button type="primary" :loading="saving" :disabled="!loaded || !Object.keys(changed).length || loading" @click="save">保存修改</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <el-alert title="全部设置已接入运行，修改保存后约 30 秒内生效（读取缓存刷新）。" type="success" :closable="false" show-icon />
    <section class="panel" v-loading="loading">
      <el-form label-position="top" :disabled="saving || !loaded" @submit.prevent="save">
        <div class="settings-grid">
          <el-form-item v-for="spec in specs" :key="spec.key">
            <template #label><span>{{ spec.label }}</span><el-tag v-if="!spec.runtime" size="small" type="info" class="config-tag">仅保存</el-tag></template>
            <el-select v-if="spec.kind === 'mode'" v-model="values[spec.key]" placeholder="未配置，保持默认策略"><el-option label="开放注册（无邀请码需审核）" value="open" /><el-option label="仅限邀请码注册" value="invite_only" /><el-option label="关闭注册" value="closed" /></el-select>
            <el-select v-else-if="spec.kind === 'switch'" v-model="values[spec.key]" placeholder="未配置，保持默认策略"><el-option label="开启" value="on" /><el-option label="关闭" value="off" /></el-select>
            <el-input v-else v-model="values[spec.key]" :placeholder="spec.hint" :inputmode="spec.kind === 'int' ? 'numeric' : 'decimal'" />
            <p class="setting-hint">{{ spec.hint }}</p>
          </el-form-item>
        </div>
      </el-form>
    </section>
  </div>
</template>
<style scoped>.settings-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px 40px; max-width: 1000px; }.config-tag { margin-left: 10px; }.setting-hint { color: var(--muted); font-size: 12px; line-height: 1.6; margin: 8px 0 0; }.settings-grid :deep(.el-form-item__content) { display: block; }@media(max-width: 760px) { .settings-grid { grid-template-columns: 1fr; gap: 0; } }</style>
