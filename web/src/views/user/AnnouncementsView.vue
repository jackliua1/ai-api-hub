<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import type { PublicAnnouncement } from '@/api/types'
import { publicApi } from '@/api/public'
import ErrorState from '@/components/ErrorState.vue'
import PageHeader from '@/components/PageHeader.vue'
import SafeMarkdown from '@/components/SafeMarkdown.vue'
import StatusTag from '@/components/StatusTag.vue'
import { errorMessage, formatDate } from '@/utils/format'

const rows = ref<PublicAnnouncement[]>([]), loading = ref(false), error = ref('')
const page = ref(1), pageSize = 10
let active = true, generation = 0
const pageRows = computed(() => rows.value.slice((page.value - 1) * pageSize, page.value * pageSize))

async function load() {
  const current = ++generation
  loading.value = true; error.value = ''
  try {
    const result = await publicApi.announcements()
    if (!active || current !== generation) return
    rows.value = result.items.slice(0, 100)
    page.value = 1
  } catch (cause) {
    if (active && current === generation) error.value = errorMessage(cause)
  } finally {
    if (active && current === generation) loading.value = false
  }
}
onMounted(load)
onBeforeUnmount(() => { active = false; generation++ })
</script>

<template>
  <div class="page-stack announcements-page">
    <PageHeader title="公告" description="平台服务通知、功能更新与价格调整信息">
      <el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
    </PageHeader>
    <ErrorState v-if="error" :message="error" @retry="load" />
    <div v-if="loading && !rows.length" class="panel panel-placeholder" role="status">正在加载公告…</div>
    <el-empty v-else-if="!loading && !error && !rows.length" description="暂时没有已发布公告" :image-size="96" />
    <template v-else-if="rows.length">
      <section class="announcement-card-list" aria-label="平台公告" :aria-busy="loading">
        <article v-for="announcement in pageRows" :key="announcement.id" class="panel announcement-card">
          <header class="announcement-heading"><StatusTag :value="announcement.level" /><h2>{{ announcement.title }}</h2><time>{{ formatDate(announcement.published_at) }}</time></header>
          <SafeMarkdown :content="announcement.content" />
        </article>
      </section>
      <div v-if="rows.length > pageSize" class="table-footer"><el-pagination v-model:current-page="page" :page-size="pageSize" :total="rows.length" layout="total, prev, pager, next" /></div>
    </template>
  </div>
</template>

<style scoped>
.announcements-page { gap: 20px; }.announcement-card-list { display: grid; gap: 16px; max-width: 1040px; width: 100%; margin: 0 auto; }.announcement-card { padding: 20px 24px; }.announcement-heading { display: flex; align-items: center; gap: 12px; margin-bottom: 14px; min-width: 0; }.announcement-heading h2 { flex: 1; font-size: 16px; line-height: 1.5; min-width: 0; overflow-wrap: anywhere; }.announcement-heading time { color: var(--muted); font-size: 11px; white-space: nowrap; }.panel-placeholder { text-align: center; color: var(--muted); padding: 44px; }.table-footer { display: flex; justify-content: center; }
@media (max-width: 680px) { .announcement-card { padding: 17px; }.announcement-heading { align-items: flex-start; flex-wrap: wrap; }.announcement-heading h2 { order: 3; flex-basis: 100%; }.announcement-heading time { margin-left: auto; } }
</style>
