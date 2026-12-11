<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Refresh, Search } from '@element-plus/icons-vue'
import { insightsApi, type AlertLevel, type AlertRow, type AlertSortKey, type AlertStatus } from '@/api/insights'
import { ApiError } from '@/api/http'
import { useServerSort } from '@/composables/serverSort'
import { errorMessage, formatDate } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
import StatusTag from '@/components/StatusTag.vue'
const rows = ref<AlertRow[]>([]), total = ref(0), page = ref(1), size = ref(20)
const loading = ref(false), error = ref(''), resolving = ref(false)
// status 默认 open（与首页“未关闭告警”口径一致）；level 空串表示不过滤。
const filters = reactive({ q: '', status: 'open' as AlertStatus, level: '' as AlertLevel | '' })
// 可排序列 = 后端 alertSortKeys 白名单：created_at / level / resolved_at。
const { onSortChange, sortParams } = useServerSort<AlertSortKey>(() => { page.value = 1; void load() })
let generation = 0
async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const result = await insightsApi.alerts({ ...filters, ...sortParams(), page: page.value, page_size: size.value })
    if (current !== generation) return
    // resolve 可能把当前页清空（open 过滤下整行消失），退回实际存在的最后一页重读。
    const last = Math.max(1, Math.ceil(result.total / size.value))
    if (page.value > last) { page.value = last; await load(); return }
    rows.value = result.items; total.value = result.total
  } catch (cause) { if (current === generation) error.value = errorMessage(cause) }
  finally { if (current === generation) loading.value = false }
}
function search() { page.value = 1; void load() }
// 手动 resolve（design 4.13）：后端幂等——重复 resolve 同样返回 200，不存在的 id 返回 404/40400。
// status 过滤为 open 时，resolve 成功后该行从列表消失是正确行为，重读当前页即可。
async function resolve(row: AlertRow) {
  if (resolving.value) return
  try { await ElMessageBox.confirm(`确认将告警 #${row.id} 标记为已解决？`, '确认标记解决', { confirmButtonText: '标记解决', cancelButtonText: '取消' }) }
  catch { return }
  resolving.value = true
  try {
    await insightsApi.resolveAlert(row.id)
    ElMessage.success('告警已标记解决'); await load()
  } catch (cause) {
    if (cause instanceof ApiError && (cause.status === 404 || cause.code === 40400)) { ElMessage.info('告警已不存在'); await load() }
    else ElMessage.error(errorMessage(cause))
  } finally { resolving.value = false }
}
onMounted(load)
</script>
<template>
  <div class="page-stack">
    <PageHeader title="告警" description="跟踪渠道、结算与系统级异常的未关闭告警及其处理进度"><el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel">
      <el-form inline class="toolbar" @submit.prevent="search">
        <el-form-item label="状态"><el-select v-model="filters.status" aria-label="告警状态" @change="search"><el-option label="未关闭" value="open" /><el-option label="已关闭" value="resolved" /><el-option label="全部状态" value="all" /></el-select></el-form-item>
        <el-form-item label="级别"><el-select v-model="filters.level" aria-label="告警级别" @change="search"><el-option label="全部级别" value="" /><el-option label="严重" value="critical" /><el-option label="警告" value="warning" /><el-option label="提示" value="info" /></el-select></el-form-item>
        <el-form-item label="关键词"><el-input v-model="filters.q" clearable placeholder="消息或来源" /></el-form-item>
        <el-button type="primary" :icon="Search" native-type="submit" :loading="loading">查询</el-button>
      </el-form>
      <el-table :data="rows" v-loading="loading" row-key="id" stripe empty-text="没有符合条件的告警" @sort-change="onSortChange">
        <el-table-column label="级别" prop="level" width="90" sortable="custom"><template #default="{ row }"><StatusTag :value="row.level" /></template></el-table-column>
        <el-table-column label="状态" width="95"><template #default="{ row }"><StatusTag :value="row.status" /></template></el-table-column>
        <el-table-column prop="message" label="告警消息" min-width="280" show-overflow-tooltip />
        <el-table-column label="来源" min-width="150"><template #default="{ row }">{{ row.source_type || '—' }} <span v-if="row.source_id != null" class="muted">#{{ row.source_id }}</span></template></el-table-column>
        <el-table-column label="首次时间" prop="created_at" min-width="185" sortable="custom"><template #default="{ row }">{{ formatDate(row.created_at) }}</template></el-table-column>
        <el-table-column label="最近发生" min-width="185"><template #default="{ row }">{{ formatDate(row.last_seen_at) }}</template></el-table-column>
        <el-table-column label="解决时间" prop="resolved_at" min-width="185" sortable="custom"><template #default="{ row }">{{ formatDate(row.resolved_at) }}</template></el-table-column>
        <el-table-column label="操作" width="110" fixed="right"><template #default="{ row }"><el-button v-if="row.status === 'open'" link type="primary" :disabled="resolving" @click="resolve(row)">标记解决</el-button><span v-else class="muted">—</span></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :page-sizes="[20, 50, 100]" :total="total" layout="total, sizes, prev, pager, next" @current-change="load" @size-change="search" /></div>
    </section>
  </div>
</template>
