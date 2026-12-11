<script setup lang="ts">
import { computed, onMounted, watch } from 'vue'
import { Setting } from '@element-plus/icons-vue'

// Column visibility picker for wide admin tables: the parent binds the hidden
// column keys and renders columns with v-if; the choice persists per view in
// localStorage so it survives reloads. Columns outside the list always render.
const props = defineProps<{
  storageKey: string
  columns: { key: string; label: string }[]
}>()

const hidden = defineModel<string[]>({ required: true })

const storageName = computed(() => `ai-api-hub.columns.${props.storageKey}`)

const visibleKeys = computed<string[]>({
  get: () => props.columns.filter(column => !hidden.value.includes(column.key)).map(column => column.key),
  set: keys => { hidden.value = props.columns.filter(column => !keys.includes(column.key)).map(column => column.key) },
})

function storedHidden(): string[] | null {
  try {
    const raw = localStorage.getItem(storageName.value)
    if (!raw) return null
    const parsed: unknown = JSON.parse(raw)
    if (!Array.isArray(parsed)) return null
    const known = new Set(props.columns.map(column => column.key))
    return parsed.filter((key): key is string => typeof key === 'string' && known.has(key))
  } catch {
    return null
  }
}

onMounted(() => {
  const stored = storedHidden()
  if (stored) hidden.value = stored
})

watch(hidden, value => {
  try { localStorage.setItem(storageName.value, JSON.stringify(value)) } catch { /* local storage may be unavailable */ }
}, { deep: true })

function resetColumns() {
  hidden.value = []
}
</script>

<template>
  <el-popover placement="bottom-end" trigger="click" :width="220">
    <template #reference>
      <button class="column-settings-trigger" type="button" aria-label="设置显示的表格列" title="列设置">
        <el-icon><Setting /></el-icon>
        <span>列设置</span>
      </button>
    </template>
    <section class="column-settings-panel" aria-label="选择要显示的表格列">
      <el-checkbox-group v-model="visibleKeys">
        <el-checkbox v-for="column in columns" :key="column.key" :value="column.key">{{ column.label }}</el-checkbox>
      </el-checkbox-group>
      <el-button size="small" text @click="resetColumns">全部显示</el-button>
    </section>
  </el-popover>
</template>

<style scoped>
.column-settings-trigger { height: 32px; padding: 0 12px; display: inline-flex; align-items: center; gap: 6px; border: 1px solid var(--line); border-radius: 7px; background: transparent; color: var(--text-regular); cursor: pointer; font-size: 12px; }
.column-settings-trigger:hover { border-color: var(--accent-border); background: var(--surface-hover); }
.column-settings-trigger:focus-visible { outline: 2px solid var(--accent-soft); outline-offset: 2px; }
.column-settings-panel { display: flex; flex-direction: column; gap: 12px; }
.column-settings-panel :deep(.el-checkbox-group) { display: flex; flex-direction: column; gap: 2px; }
</style>
