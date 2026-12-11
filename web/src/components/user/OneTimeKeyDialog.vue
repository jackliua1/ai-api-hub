<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'

const props = defineProps<{ secret: string }>()
const emit = defineEmits<{ close: [] }>()
const copying = ref(false), copyMessage = ref('')
let active = true

async function copy() {
  if (copying.value || !props.secret) return
  copying.value = true
  copyMessage.value = ''
  try {
    if (!navigator.clipboard?.writeText) throw new Error('clipboard unavailable')
    await navigator.clipboard.writeText(props.secret)
    if (active) copyMessage.value = '已复制，请妥善保存'
  } catch {
    if (active) copyMessage.value = '无法访问剪贴板，请手动选中并复制密钥'
  } finally {
    if (active) copying.value = false
  }
}

onBeforeUnmount(() => { active = false })
</script>

<template>
  <el-dialog :model-value="true" title="密钥已签发，请立即保存" width="600px" class="one-time-key-dialog" :close-on-click-modal="false" destroy-on-close @update:model-value="(open: boolean) => { if (!open) emit('close') }" @close="emit('close')">
    <el-alert title="完整密钥仅此一次展示。关闭弹窗或离开页面后将无法找回，丢失后请吊销并重新签发。" type="warning" :closable="false" show-icon />
    <div class="one-time-key-value" data-testid="one-time-key" tabindex="0" aria-label="本次签发的完整 API 密钥">{{ secret }}</div>
    <p class="muted">请将密钥保存在安全的位置，不要发送到公开聊天、代码仓库或截图中。</p>
    <p v-if="copyMessage" role="status" class="copy-message">{{ copyMessage }}</p>
    <template #footer>
      <el-button :loading="copying" :disabled="copying" @click="copy">复制完整密钥</el-button>
      <el-button type="primary" @click="emit('close')">我已保存，关闭</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.one-time-key-value { margin-block: 20px; padding: 18px; border: 1px solid var(--accent-border); border-radius: 8px; background: var(--surface-soft); font: 14px/1.8 Consolas, monospace; overflow-wrap: anywhere; user-select: all; }
.one-time-key-value:focus-visible { outline: 2px solid var(--accent); outline-offset: 3px; }
.copy-message { font-size: 13px; color: var(--accent-soft); }
</style>
