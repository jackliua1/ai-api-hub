<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { defaultThemeColor, themePresets, useThemeStore } from '@/stores/theme'

const theme = useThemeStore()

function applyThemeColor(value: string | null) {
  if (value && theme.setColor(value)) ElMessage.success('主题颜色已应用并保存在当前浏览器')
}

function resetThemeColor() {
  theme.reset()
  ElMessage.success('已恢复默认主题颜色')
}
</script>

<template>
  <el-popover placement="bottom-end" trigger="click" :width="280" popper-class="theme-picker-popper">
    <template #reference>
      <button class="theme-picker-trigger" type="button" aria-label="打开主题颜色设置" title="主题颜色">
        <span class="theme-picker-indicator" :style="{ backgroundColor: theme.primary }" />
        <span class="theme-picker-label">主题</span>
      </button>
    </template>
    <section class="theme-picker-panel" aria-label="界面主题颜色设置">
      <div class="theme-picker-heading">
        <strong>界面主题色</strong>
        <span>{{ theme.primary.toUpperCase() }}</span>
      </div>
      <div class="theme-picker-options">
        <el-color-picker :model-value="theme.primary" color-format="hex" :show-alpha="false" aria-label="自定义主题颜色" @change="applyThemeColor" />
        <div class="theme-picker-presets" role="group" aria-label="主题颜色预设">
          <button v-for="preset in themePresets" :key="preset.value" type="button" class="theme-picker-swatch" :class="{ selected: theme.primary === preset.value }" :style="{ '--swatch-color': preset.value }" :aria-label="preset.name" :aria-pressed="theme.primary === preset.value" :title="preset.name" @click="applyThemeColor(preset.value)" />
        </div>
      </div>
      <el-button size="small" :disabled="theme.primary === defaultThemeColor" @click="resetThemeColor">恢复默认</el-button>
    </section>
  </el-popover>
</template>

<style scoped>
.theme-picker-trigger { min-width: 64px; height: 34px; padding: 0 9px; display: inline-flex; align-items: center; justify-content: center; gap: 8px; border: 1px solid var(--line); border-radius: 7px; background: transparent; color: var(--text-regular); cursor: pointer; font-size: 12px; }
.theme-picker-trigger:hover { border-color: var(--accent-border); background: var(--surface-hover); }
.theme-picker-trigger:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.theme-picker-indicator { width: 14px; height: 14px; flex: 0 0 auto; border: 1px solid var(--line); border-radius: 50%; }
.theme-picker-panel { display: flex; flex-direction: column; gap: 16px; }
.theme-picker-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.theme-picker-heading strong { color: var(--text-primary); font-size: 13px; }
.theme-picker-heading span { color: var(--muted); font: 11px Consolas, monospace; }
.theme-picker-options { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.theme-picker-presets { display: flex; align-items: center; gap: 8px; }
.theme-picker-swatch { width: 22px; height: 22px; padding: 0; border: 2px solid transparent; border-radius: 50%; background: var(--swatch-color); cursor: pointer; }
.theme-picker-swatch.selected { outline: 2px solid var(--accent); outline-offset: 2px; }
.theme-picker-swatch:focus-visible { outline: 2px solid var(--accent); outline-offset: 3px; }
</style>
