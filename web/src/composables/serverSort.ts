import { ref } from 'vue'

// Server-side table sorting for the paginated admin lists: the table emits
// sort-change, the view reloads page 1 with the whitelist-backed `sort` and
// `order` query params. An empty sort falls back to the server default.
// K is the endpoint's sort whitelist (the props of its sortable columns);
// it defaults to string so untyped callers keep the previous behavior.
export function useServerSort<K extends string = string>(reload: () => void) {
  const sort = ref<'' | K>('')
  const order = ref<'asc' | 'desc'>('desc')

  function onSortChange({ prop, order: direction }: { prop?: string; order?: 'ascending' | 'descending' | null }) {
    if (!direction || !prop) {
      sort.value = ''
    } else {
      sort.value = prop as K
      order.value = direction === 'ascending' ? 'asc' : 'desc'
    }
    reload()
  }

  function sortParams(): { sort: K; order: 'asc' | 'desc' } | Record<string, never> {
    return sort.value ? { sort: sort.value, order: order.value } : {}
  }

  return { sort, order, onSortChange, sortParams }
}
