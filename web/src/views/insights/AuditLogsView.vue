<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { Refresh, Search } from '@element-plus/icons-vue'
import { insightsApi, type AuditRow } from '@/api/insights'
import { useServerSort } from '@/composables/serverSort'
import { errorMessage, formatDate } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
import ErrorState from '@/components/ErrorState.vue'
const rows = ref<AuditRow[]>([]), total = ref(0), page = ref(1), size = ref(20)
const loading = ref(false), error = ref(''), drawer = ref(false), detail = ref<AuditRow>()
const filters = reactive({ q: '', action: '', admin: undefined as number | undefined, range: '7d' })
const { onSortChange, sortParams } = useServerSort(() => { page.value = 1; void load() })
let generation = 0
async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const result = await insightsApi.audit({ ...filters, ...sortParams(), page: page.value, page_size: size.value })
    if (current === generation) { rows.value = result.items; total.value = result.total }
  } catch (cause) { if (current === generation) error.value = errorMessage(cause) }
  finally { if (current === generation) loading.value = false }
}
function search() { page.value = 1; void load() }
function show(row: AuditRow) { detail.value = row; drawer.value = true }
onMounted(load)
</script>
<template>
  <div class="page-stack">
    <PageHeader title="操作审计" description="追溯管理员操作、处理对象与操作详情"><el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button></PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <section class="panel">
      <el-form inline class="toolbar" @submit.prevent="search"><el-form-item label="关键词"><el-input v-model="filters.q" clearable placeholder="动作或详情" /></el-form-item><el-form-item label="动作"><el-input v-model="filters.action" clearable placeholder="前缀，如 user." /></el-form-item><el-form-item label="管理员 ID"><el-input-number v-model="filters.admin" :min="1" :precision="0" :controls="false" placeholder="不限" style="width: 120px" /></el-form-item><el-form-item><el-select v-model="filters.range" aria-label="时间范围"><el-option label="近 7 天" value="7d" /><el-option label="近 30 天" value="30d" /><el-option label="全部时间" value="" /></el-select></el-form-item><el-button type="primary" :icon="Search" native-type="submit" :loading="loading">查询</el-button></el-form>
      <el-table :data="rows" v-loading="loading" row-key="id" stripe empty-text="没有符合条件的审计记录" @sort-change="onSortChange">
        <el-table-column label="时间" prop="created_at" min-width="185" sortable="custom"><template #default="{ row }">{{ formatDate(row.created_at) }}</template></el-table-column>
        <el-table-column label="管理员" min-width="140"><template #default="{ row }">{{ row.admin_name }} <span class="muted">#{{ row.admin_id }}</span></template></el-table-column>
        <el-table-column prop="action" label="动作" min-width="180" />
        <el-table-column label="处理对象" min-width="170"><template #default="{ row }">{{ row.target_type || '—' }} <span v-if="row.target_id != null" class="muted">#{{ row.target_id }}</span></template></el-table-column>
        <el-table-column label="IP" min-width="140"><template #default="{ row }">{{ row.ip || '—' }}</template></el-table-column>
        <el-table-column label="操作" width="100" fixed="right"><template #default="{ row }"><el-button type="primary" link @click="show(row)">查看详情</el-button></template></el-table-column>
      </el-table>
      <div class="table-footer"><el-pagination v-model:current-page="page" v-model:page-size="size" :page-sizes="[20, 50, 100]" :total="total" layout="total, sizes, prev, pager, next" @current-change="load" @size-change="search" /></div>
    </section>
    <el-drawer v-model="drawer" title="操作详情" size="min(560px, 92vw)"><template v-if="detail"><el-descriptions :column="1" border><el-descriptions-item label="动作">{{ detail.action }}</el-descriptions-item><el-descriptions-item label="时间">{{ formatDate(detail.created_at) }}</el-descriptions-item><el-descriptions-item label="管理员">{{ detail.admin_name }} #{{ detail.admin_id }}</el-descriptions-item><el-descriptions-item label="对象">{{ detail.target_type || '—' }} / {{ detail.target_id ?? '—' }}</el-descriptions-item></el-descriptions><h3 style="margin-top: 24px">记录内容</h3><pre class="json-block">{{ detail.detail == null ? '此操作未记录附加详情' : JSON.stringify(detail.detail, null, 2) }}</pre></template></el-drawer>
  </div>
</template>
