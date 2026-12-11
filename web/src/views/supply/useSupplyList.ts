import { onMounted, onScopeDispose, ref, shallowRef } from 'vue'
import { ElMessageBox } from 'element-plus'
import type { Page } from '@/api/http'
import { errorMessage } from '@/utils/format'

/** The supply endpoints return complete lists, so callers filter locally. */
export function useSupplyList<T>(fetcher: () => Promise<Page<T>>, immediate = true) {
  const items = shallowRef<T[]>([])
  const loading = ref(false)
  const error = ref('')
  let sequence = 0
  let disposed = false

  async function reload(): Promise<boolean> {
    const current = ++sequence
    loading.value = true
    error.value = ''
    try {
      const page = await fetcher()
      if (disposed || current !== sequence) return false
      items.value = page.items
      return true
    } catch (cause) {
      if (!disposed && current === sequence) error.value = errorMessage(cause)
      return false
    } finally {
      if (!disposed && current === sequence) loading.value = false
    }
  }

  function reset() {
    sequence++
    items.value = []
    error.value = ''
    loading.value = false
  }

  if (immediate) onMounted(() => { void reload() })
  onScopeDispose(() => { disposed = true; sequence++ })
  return { items, loading, error, reload, reset }
}

export async function confirmSupplyAction(message: string, title = '确认操作'): Promise<boolean> {
  try {
    await ElMessageBox.confirm(message, title, {
      type: 'warning',
      confirmButtonText: '确认',
      cancelButtonText: '取消',
      closeOnClickModal: false,
    })
    return true
  } catch {
    return false
  }
}

export function isHttpUrl(value: string): boolean {
  try {
    return ['http:', 'https:'].includes(new URL(value).protocol)
  } catch {
    return false
  }
}
