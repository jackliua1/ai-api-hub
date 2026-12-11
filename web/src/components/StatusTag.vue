<script setup lang="ts">
import { computed } from 'vue'
const props = defineProps<{ value: string | null | undefined; label?: string }>()
const labels: Record<string, string> = {
  active: '正常', paused: '已暂停', pending: '待审核', disabled: '已禁用', enabled: '已启用', auto_disabled: '自动停用', revoked: '已吊销',
  on: '已上架', off: '已下架', ok: '成功', error: '失败', confirmed: '已入账', rejected: '已拒绝', closed: '已关闭',
  settled: '已结算', failed: '结算失败', collected: '已处理追缴', waived: '已豁免', admin: '管理员', user: '用户',
  normal: '普通', notice: '通知', important: '重要', recharge: '充值', consume: '消费', adjust: '调整',
  open: '未关闭', resolved: '已关闭', critical: '严重', warning: '警告', info: '提示',
}
const type = computed(() => {
  if (['active', 'enabled', 'on', 'ok', 'confirmed', 'settled', 'resolved'].includes(props.value || '')) return 'success'
  if (['pending', 'failed', 'auto_disabled', 'important', 'warning'].includes(props.value || '')) return 'warning'
  if (['error', 'rejected', 'disabled', 'revoked', 'critical', 'open'].includes(props.value || '')) return 'danger'
  return 'info'
})
const text = computed(() => props.label ?? (props.value ? labels[props.value] || props.value : '—'))
</script>
<template><el-tag :type="type" effect="light" size="small">{{ text }}</el-tag></template>
