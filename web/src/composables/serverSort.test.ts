import { describe, expect, it, vi } from 'vitest'
import { useServerSort } from './serverSort'

describe('useServerSort', () => {
  it('maps the table sort event onto query params and reloads', () => {
    const reload = vi.fn()
    const { onSortChange, sortParams } = useServerSort(reload)

    onSortChange({ prop: 'balance', order: 'descending' })
    expect(sortParams()).toEqual({ sort: 'balance', order: 'desc' })
    expect(reload).toHaveBeenCalledTimes(1)

    onSortChange({ prop: 'total_spent', order: 'ascending' })
    expect(sortParams()).toEqual({ sort: 'total_spent', order: 'asc' })
  })

  it('clears the sort when the user cancels column sorting', () => {
    const reload = vi.fn()
    const { onSortChange, sortParams } = useServerSort(reload)

    onSortChange({ prop: 'cost', order: 'ascending' })
    onSortChange({ prop: 'cost', order: null })
    expect(sortParams()).toEqual({})
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('sends nothing while no column is sorted', () => {
    const { sortParams } = useServerSort(vi.fn())
    expect(sortParams()).toEqual({})
  })
})
