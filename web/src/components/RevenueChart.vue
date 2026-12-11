<script setup lang="ts">
import { onMounted, onBeforeUnmount, ref, watch } from 'vue'
import { init, use, type ECharts } from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, LegendComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import type { UsageRow } from '@/api/insights'
import { useThemeStore } from '@/stores/theme'
use([LineChart, GridComponent, TooltipComponent, LegendComponent, CanvasRenderer])
const props = defineProps<{ rows: UsageRow[] }>()
const theme = useThemeStore()
const container = ref<HTMLElement>()
let chart: ECharts | undefined, observer: ResizeObserver | undefined
function render() {
  const rows = [...props.rows].sort((a, b) => (a.date || '').localeCompare(b.date || ''))
  const styles = getComputedStyle(document.documentElement)
  const token = (name: string) => styles.getPropertyValue(name).trim()
  const accent = token('--accent') || theme.primary
  const surface = token('--surface'), text = token('--text-primary'), regular = token('--text-regular')
  const muted = token('--muted'), line = token('--line')
  chart?.setOption({
    color: [accent, token('--warning'), regular],
    animationDuration: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 0 : 250,
    tooltip: { trigger: 'axis', backgroundColor: surface, borderColor: line, textStyle: { color: text }, axisPointer: { lineStyle: { color: muted } } },
    legend: { top: 0, right: 0, textStyle: { color: regular }, itemWidth: 14, itemHeight: 3 },
    grid: { left: 20, right: 20, top: 44, bottom: 12, containLabel: true },
    xAxis: { type: 'category', data: rows.map(row => row.date), boundaryGap: false, axisLine: { lineStyle: { color: line } }, axisLabel: { color: muted } },
    yAxis: { type: 'value', name: '元', nameTextStyle: { color: muted }, axisLabel: { color: muted }, splitLine: { lineStyle: { color: line, type: 'dashed' } } },
    series: [
      { name: '收入', type: 'line', smooth: .25, symbolSize: 6, data: rows.map(row => row.cost), areaStyle: { opacity: .12, color: { type: 'linear', x: 0, y: 0, x2: 0, y2: 1, colorStops: [{ offset: 0, color: accent }, { offset: 1, color: surface }] } } },
      { name: '上游成本', type: 'line', smooth: .25, symbolSize: 6, data: rows.map(row => row.upstream_cost) },
      { name: '利润', type: 'line', smooth: .25, symbolSize: 6, data: rows.map(row => row.profit) },
    ],
  }, true)
}
onMounted(() => {
  if (!container.value) return
  chart = init(container.value)
  observer = new ResizeObserver(() => chart?.resize())
  observer.observe(container.value)
  render()
})
watch(() => props.rows, render)
watch(() => theme.primary, render)
onBeforeUnmount(() => { observer?.disconnect(); chart?.dispose() })
</script>
<template><div ref="container" class="revenue-chart" role="img" aria-label="收入、上游成本与利润趋势图" /></template>
<style scoped>.revenue-chart { width: 100%; height: 310px; }</style>
