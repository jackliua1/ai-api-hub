<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import type { ApiKey, IssueKeyInput, UpdateKeyInput } from '@/api/types'

const props = withDefaults(defineProps<{ initial?: ApiKey | null; busy?: boolean }>(), { initial: null, busy: false })
const emit = defineEmits<{ submit: [input: IssueKeyInput | UpdateKeyInput]; cancel: [] }>()
const values = reactive({
  name: '', status: 'enabled' as 'enabled' | 'disabled', rate_limit_rpm: '', concurrency_limit: '',
  daily_spend_limit: '', models: '', ips: '', expires_at: '',
})
const validationError = ref('')

function localDateTime(iso: string | null | undefined) {
  if (!iso) return ''
  const date = new Date(iso)
  if (!Number.isFinite(date.getTime())) return ''
  return new Date(date.getTime() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 23)
}

watch(() => props.initial, key => {
  values.name = key?.name ?? ''
  values.status = key?.status === 'disabled' ? 'disabled' : 'enabled'
  values.rate_limit_rpm = key?.rate_limit_rpm == null ? '' : String(key.rate_limit_rpm)
  values.concurrency_limit = key?.concurrency_limit == null ? '' : String(key.concurrency_limit)
  values.daily_spend_limit = key?.daily_spend_limit == null ? '' : String(key.daily_spend_limit)
  values.models = (key?.allowed_models ?? []).join('\n')
  values.ips = (key?.ip_whitelist ?? []).join('\n')
  values.expires_at = localDateTime(key?.expires_at)
  validationError.value = ''
}, { immediate: true })

function positiveInteger(raw: string, label: string) {
  if (!raw.trim()) return null
  const number = Number(raw)
  if (!Number.isSafeInteger(number) || number <= 0) throw new Error(`${label}须为正整数，留空使用全局默认`)
  return number
}

function entries(raw: string, label: string) {
  const list = raw.split(/[,，\n]/).map(item => item.trim()).filter(Boolean)
  if (list.some(item => new TextEncoder().encode(item).length > 255)) throw new Error(`${label}每项最长 255 字节`)
  return [...new Set(list)]
}

function submit() {
  if (props.busy || props.initial?.status === 'revoked') return
  validationError.value = ''
  try {
    const name = values.name.trim()
    if (new TextEncoder().encode(name).length > 64) throw new Error('名称最长 64 字节，请适当缩短')
    const dailyLimit = values.daily_spend_limit.trim() ? Number(values.daily_spend_limit) : null
    if (dailyLimit != null && (!Number.isFinite(dailyLimit) || dailyLimit < 0)) throw new Error('当日消费限额须为非负金额，0 表示不允许消费')
    let expiresAt: string | null = null
    if (values.expires_at) {
      const date = new Date(values.expires_at)
      if (!Number.isFinite(date.getTime()) || date.getTime() <= Date.now()) throw new Error('过期时间须为未来时间；留空表示长期有效')
      expiresAt = date.toISOString()
    }
    const input: Omit<UpdateKeyInput, 'status'> = {
      name: name || null,
      rate_limit_rpm: positiveInteger(values.rate_limit_rpm, '速率上限'),
      concurrency_limit: positiveInteger(values.concurrency_limit, '并发上限'),
      daily_spend_limit: dailyLimit,
      allowed_models: entries(values.models, '模型白名单'),
      ip_whitelist: entries(values.ips, 'IP 白名单'),
      expires_at: expiresAt,
    }
    emit('submit', props.initial ? { ...input, status: values.status } : input)
  } catch (error) {
    validationError.value = error instanceof Error ? error.message : '请检查密钥配置'
  }
}
</script>

<template>
  <form class="key-form" novalidate @submit.prevent="submit">
    <p class="muted">留空的限额使用平台默认值；空白名单表示不额外限制。IP / CIDR 的有效性由服务端再次校验。</p>
    <div v-if="validationError" role="alert" class="key-validation">{{ validationError }}</div>
    <div class="key-field">
      <label for="key-name">名称</label>
      <el-input id="key-name" v-model="values.name" :disabled="busy" placeholder="如：生产环境 / 测试环境" autocomplete="off" />
      <small class="muted">可选，最多 64 字节</small>
    </div>
    <div v-if="initial" class="key-field">
      <label for="key-status">状态</label>
      <el-select id="key-status" v-model="values.status" :disabled="busy" aria-label="密钥状态">
        <el-option label="启用" value="enabled" />
        <el-option label="停用" value="disabled" />
      </el-select>
    </div>
    <div class="key-grid">
      <div class="key-field">
        <label for="key-rpm">速率上限（次 / 分钟）</label>
        <el-input id="key-rpm" v-model="values.rate_limit_rpm" :disabled="busy" type="number" min="1" step="1" inputmode="numeric" placeholder="留空使用全局默认" />
      </div>
      <div class="key-field">
        <label for="key-concurrency">并发上限</label>
        <el-input id="key-concurrency" v-model="values.concurrency_limit" :disabled="busy" type="number" min="1" step="1" inputmode="numeric" placeholder="留空使用全局默认" />
      </div>
      <div class="key-field">
        <label for="key-daily-limit">当日消费限额（元）</label>
        <el-input id="key-daily-limit" v-model="values.daily_spend_limit" :disabled="busy" type="number" min="0" step="0.000001" inputmode="decimal" placeholder="留空不限，0 表示不允许消费" />
      </div>
      <div class="key-field">
        <label for="key-expires">过期时间（本地时间）</label>
        <input id="key-expires" v-model="values.expires_at" class="key-datetime" type="datetime-local" step="0.001" :disabled="busy">
        <small class="muted">留空长期有效；保存时转换为 ISO 时间</small>
      </div>
    </div>
    <div class="key-field">
      <label for="key-models">模型白名单</label>
      <el-input id="key-models" v-model="values.models" :disabled="busy" type="textarea" :rows="3" placeholder="每行一个模型名，或使用逗号分隔；留空为全部在售模型" />
    </div>
    <div class="key-field">
      <label for="key-ips">来源 IP / CIDR 白名单</label>
      <el-input id="key-ips" v-model="values.ips" :disabled="busy" type="textarea" :rows="3" placeholder="如 203.0.113.10 或 203.0.113.0/24；每行一个或逗号分隔" />
      <small class="muted">留空不限制来源 IP</small>
    </div>
    <div class="key-form-actions">
      <el-button :disabled="busy" @click="emit('cancel')">取消</el-button>
      <el-button type="primary" native-type="submit" :loading="busy" :disabled="busy || initial?.status === 'revoked'">{{ initial ? '保存配置' : '签发密钥' }}</el-button>
    </div>
  </form>
</template>

<style scoped>
.key-form { display: grid; gap: 20px; }
.key-form > p { margin: 0; line-height: 1.7; }
.key-field { display: grid; gap: 8px; align-content: start; min-width: 0; }
.key-field label { font-size: 13px; color: var(--text-regular); }
.key-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 20px 16px; }
.key-field .el-select { width: 100%; }
.key-datetime { min-width: 0; width: 100%; min-height: 34px; box-sizing: border-box; border: 1px solid var(--el-border-color); border-radius: 4px; padding: 6px 10px; font: inherit; font-size: 13px; color: var(--text-primary); background: var(--surface); }
.key-datetime:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.key-datetime:disabled { background: var(--surface-muted); color: var(--muted); }
.key-validation { color: var(--danger); padding: 12px; border: 1px solid var(--danger-border); border-radius: 6px; background: var(--danger-surface); font-size: 13px; }
.key-form-actions { display: flex; justify-content: flex-end; gap: 10px; padding-top: 4px; }
@media (max-width: 600px) { .key-grid { grid-template-columns: 1fr; } }
</style>
