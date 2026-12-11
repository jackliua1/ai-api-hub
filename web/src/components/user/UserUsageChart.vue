<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { BarChart } from 'echarts/charts'
import { GridComponent, TooltipComponent } from 'echarts/components'
import { init, use, type ECharts } from 'echarts/core'
import { CanvasRenderer } from 'echarts/renderers'
import type { UserUsageRow } from '@/api/types'
import { useThemeStore } from '@/stores/theme'
import { usageGroupLabel, type UsageGroup } from '@/utils/user-metrics'

use([BarChart, GridComponent, TooltipComponent, CanvasRenderer])
const props = defineProps<{ rows: UserUsageRow[]; group: UsageGroup }>()
const theme = useThemeStore()
const host = ref<HTMLElement>()
let chart: ECharts | undefined
let observer: ResizeObserver | undefined

function render() {
  if (!chart) return
  const styles = getComputedStyle(document.documentElement)
  const color = (name: string, fallback: string) => styles.getPropertyValue(name).trim() || fallback
  const accent = color('--accent', theme.primary)
  const surface = color('--surface', '#fff')
  const text = color('--text-primary', '#29332f')
  const regular = color('--text-regular', '#48544c')
  const muted = color('--muted', '#657064')
  const line = color('--line', '#dedfd6')
  const rows = props.rows
  chart.setOption({
    color: [accent],
    animationDuration: window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ? 0 : 220,
    tooltip: {
      trigger: 'axis',
      backgroundColor: surface,
      borderColor: line,
      textStyle: { color: text },
      formatter: (entries: Array<{ dataIndex: number; marker: string; seriesName: string }>) => {
        const row = rows[entries[0]?.dataIndex]
        if (!row) return ''
        const tokens = row.total_tokens == null ? '—' : Number(row.total_tokens).toLocaleString('zh-CN')
        const calls = row.calls == null ? '—' : Number(row.calls).toLocaleString('zh-CN')
        const cost = row.cost == null ? '—' : `¥ ${Number(row.cost).toLocaleString('zh-CN', { maximumFractionDigits: 6 })}`
        return `${usageGroupLabel(row, props.group)}<br/>消费：${cost}<br/>调用：${calls}<br/>Tokens：${tokens}`
      },
    },
    grid: { left: 14, right: 18, top: 18, bottom: props.group === 'day' ? 24 : 50, containLabel: true },
    xAxis: {
      type: 'category',
      data: rows.map(row => usageGroupLabel(row, props.group)),
      axisLine: { lineStyle: { color: line } },
      axisTick: { show: false },
      axisLabel: { color: muted, interval: 'auto', rotate: props.group === 'day' ? 0 : 24, overflow: 'truncate', width: 110 },
    },
    yAxis: {
      type: 'value',
      name: '消费 · 元',
      nameTextStyle: { color: muted },
      axisLabel: { color: muted },
      splitLine: { lineStyle: { color: line, type: 'dashed' } },
    },
    series: [{
      name: '消费',
      type: 'bar',
      data: rows.map(row => row.cost ?? null),
      barMaxWidth: 30,
      itemStyle: { color: accent, borderRadius: [4, 4, 0, 0] },
      emphasis: { itemStyle: { color: theme.primary } },
    }],
    textStyle: { color: regular },
  }, true)
}

onMounted(() => {
  if (!host.value) return
  chart = init(host.value)
  if (typeof ResizeObserver !== 'undefined') {
    observer = new ResizeObserver(() => chart?.resize())
    observer.observe(host.value)
  }
  render()
})
watch(() => [props.rows, props.group], render, { deep: true })
watch(() => theme.primary, render)
onBeforeUnmount(() => { observer?.disconnect(); chart?.dispose(); chart = undefined })
</script>

<template><div ref="host" class="user-usage-chart" role="img" :aria-label="`用户用量消费图表，${group === 'day' ? '按日' : group === 'model' ? '按模型' : '按密钥'}分组`" /></template>

<style scoped>.user-usage-chart { width: 100%; height: 300px; min-width: 0; }</style>
