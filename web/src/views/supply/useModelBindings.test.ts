import { beforeEach, describe, expect, it, vi } from 'vitest'
import { supplyApi, type Channel, type ChannelModel } from '@/api/supply'
import { ModelBindingSyncError, useModelBindings } from './useModelBindings'

vi.mock('@/api/supply', () => ({
  supplyApi: {
    mappings: vi.fn(),
    createMapping: vi.fn(),
    updateMapping: vi.fn(),
    deleteMapping: vi.fn(),
  },
}))

const channels: Channel[] = [1, 2].map(id => ({
  id, name: `channel-${id}`, provider_id: 1, protocol: '', base_url: 'http://127.0.0.1:1',
  weight: 10, priority: 1, timeout_ms: 1000, rate_limit_rpm: null,
  extra_headers: null, status: 'enabled', created_at: '', updated_at: '',
}))

function mapping(id: number, channelID = id, model = 'platform-model'): ChannelModel {
  return {
    id, channel_id: channelID, platform_model: model,
    upstream_model: `upstream-${id}`, input_cost: 1, output_cost: 2, enabled: true,
  }
}

function mockRows(rows: ChannelModel[]) {
  vi.mocked(supplyApi.mappings).mockImplementation(async channelID => {
    const items = rows.filter(row => channelID == null || row.channel_id === channelID)
    return { items, total: items.length, page: 1, page_size: items.length }
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  mockRows([])
  vi.mocked(supplyApi.updateMapping).mockImplementation(async (id, input) => ({
    id, enabled: input.enabled, upstream_model: input.upstream_model,
  }))
  vi.mocked(supplyApi.deleteMapping).mockResolvedValue(undefined)
})

describe('model channel binding workflow', () => {
  it('reconciles selected channels while preserving retained and removed edits and stable row keys', () => {
    const bindings = useModelBindings()
    bindings.startNew()
    bindings.reconcileSelection([1, 2], '')
    const first = bindings.drafts.value[0]!
    const second = bindings.drafts.value[1]!
    bindings.setUpstreamModel(first, 'vendor-alias')
    first.input_cost = 0.123456
    first.output_cost = 0.654321
    first.enabled = false
    const firstKey = first.key
    const secondKey = second.key

    bindings.reconcileSelection([2], '')
    bindings.reconcileSelection([2, 1], '')

    expect(bindings.drafts.value[0]).toBe(second)
    expect(bindings.drafts.value[0]!.key).toBe(secondKey)
    expect(bindings.drafts.value[1]).toBe(first)
    expect(bindings.drafts.value[1]).toMatchObject({
      key: firstKey, upstream_model: 'vendor-alias', input_cost: 0.123456,
      output_cost: 0.654321, enabled: false,
    })
  })

  it('updates untouched default aliases when the platform model changes but preserves custom aliases', () => {
    const bindings = useModelBindings()
    bindings.startNew()
    bindings.reconcileSelection([1], '')
    const first = bindings.drafts.value[0]!

    bindings.updatePlatformModel(' platform-one ')
    expect(first.upstream_model).toBe('platform-one')
    bindings.setUpstreamModel(first, 'vendor-specific')
    bindings.updatePlatformModel('platform-two')
    expect(first.upstream_model).toBe('vendor-specific')

    bindings.reconcileSelection([1, 2], 'platform-two')
    const second = bindings.drafts.value[1]!
    bindings.updatePlatformModel('platform-three')
    expect(second.upstream_model).toBe('platform-three')
    expect(first.upstream_model).toBe('vendor-specific')
  })

  it('sends an independent upstream alias and preserves zero and six-decimal costs', async () => {
    const bindings = useModelBindings()
    bindings.startNew()
    bindings.addDraft(channels, ' platform-model ')
    Object.assign(bindings.drafts.value[0]!, {
      upstream_model: ' vendor-specific-alias ', input_cost: 0, output_cost: 0.000001,
    })
    vi.mocked(supplyApi.createMapping).mockResolvedValue({ id: 17 })

    expect(bindings.validate(channels, true).error).toBe('')
    await bindings.sync(' platform-model ')

    expect(supplyApi.createMapping).toHaveBeenCalledWith({
      channel_id: 1, platform_model: 'platform-model', upstream_model: 'vendor-specific-alias',
      input_cost: 0, output_cost: 0.000001, enabled: true,
    })
    expect(bindings.drafts.value[0]!.id).toBe(17)
    expect(bindings.hasChanges()).toBe(false)
  })

  it('loads only the selected model and leaves unchanged persisted mappings alone', async () => {
    mockRows([mapping(1), mapping(2, 1, 'other-model')])
    const bindings = useModelBindings()

    expect(await bindings.loadModel(channels, 'platform-model')).toBe(true)
    expect(bindings.drafts.value.map(row => row.id)).toEqual([1])
    await bindings.sync('platform-model')

    expect(supplyApi.createMapping).not.toHaveBeenCalled()
    expect(supplyApi.updateMapping).not.toHaveBeenCalled()
    expect(supplyApi.deleteMapping).not.toHaveBeenCalled()
  })

  it('retries only the failed create after another mapping was already saved', async () => {
    const bindings = useModelBindings()
    bindings.startNew()
    bindings.addDraft(channels, 'platform-model')
    bindings.addDraft(channels, 'platform-model')
    vi.mocked(supplyApi.createMapping)
      .mockResolvedValueOnce({ id: 11 })
      .mockRejectedValueOnce(new Error('second channel unavailable'))
      .mockResolvedValueOnce({ id: 12 })

    await expect(bindings.sync('platform-model')).rejects.toMatchObject({
      operation: 'create', progress: { created: [11], updated: [], deleted: [] },
    })
    expect(bindings.drafts.value.map(row => row.id)).toEqual([11, undefined])
    await bindings.sync('platform-model')

    expect(supplyApi.createMapping).toHaveBeenCalledTimes(3)
    expect(vi.mocked(supplyApi.createMapping).mock.calls.map(([input]) => input.channel_id)).toEqual([1, 2, 2])
    expect(supplyApi.updateMapping).not.toHaveBeenCalled()
    expect(bindings.hasChanges()).toBe(false)
  })

  it('does not repeat a successful update when a later update fails', async () => {
    mockRows([mapping(1), mapping(2)])
    const bindings = useModelBindings()
    await bindings.loadModel(channels, 'platform-model')
    bindings.drafts.value.forEach(row => { row.upstream_model += '-edited' })
    vi.mocked(supplyApi.updateMapping)
      .mockResolvedValueOnce({ id: 1, enabled: true, upstream_model: 'upstream-1-edited' })
      .mockRejectedValueOnce(new Error('update interrupted'))
      .mockResolvedValueOnce({ id: 2, enabled: true, upstream_model: 'upstream-2-edited' })

    await expect(bindings.sync('platform-model')).rejects.toBeInstanceOf(ModelBindingSyncError)
    await bindings.sync('platform-model')

    expect(vi.mocked(supplyApi.updateMapping).mock.calls.map(([id]) => id)).toEqual([1, 2, 2])
    expect(bindings.hasChanges()).toBe(false)
  })

  it('does not repeat a successful deletion after a later deletion fails', async () => {
    mockRows([mapping(1), mapping(2)])
    const bindings = useModelBindings()
    await bindings.loadModel(channels, 'platform-model')
    bindings.removeDraft(1)
    bindings.removeDraft(0)
    vi.mocked(supplyApi.deleteMapping)
      .mockResolvedValueOnce(undefined)
      .mockRejectedValueOnce(new Error('delete interrupted'))
      .mockResolvedValueOnce(undefined)

    await expect(bindings.sync('platform-model')).rejects.toMatchObject({
      operation: 'delete', progress: { created: [], updated: [], deleted: [1] },
    })
    await bindings.sync('platform-model')

    expect(vi.mocked(supplyApi.deleteMapping).mock.calls.map(([id]) => id)).toEqual([1, 2, 2])
    expect(bindings.hasChanges()).toBe(false)
  })

  it('can replace a removed binding on the same channel without violating the unique key', async () => {
    let persisted: ChannelModel[] = [mapping(1)]
    mockRows(persisted)
    vi.mocked(supplyApi.createMapping).mockImplementation(async input => {
      if (persisted.some(row => row.channel_id === input.channel_id && row.platform_model === input.platform_model)) {
        throw new Error('duplicate channel/model')
      }
      persisted.push({ id: 2, ...input })
      return { id: 2 }
    })
    vi.mocked(supplyApi.deleteMapping).mockImplementation(async id => {
      persisted = persisted.filter(row => row.id !== id)
    })
    vi.mocked(supplyApi.updateMapping).mockImplementation(async (id, input) => {
      const row = persisted.find(row => row.id === id)!
      Object.assign(row, {
        upstream_model: input.upstream_model, input_cost: input.input_cost,
        output_cost: input.output_cost, enabled: input.enabled,
      })
      return { id, upstream_model: row.upstream_model, enabled: row.enabled }
    })
    const bindings = useModelBindings()
    await bindings.loadModel(channels, 'platform-model')
    bindings.removeDraft(0)
    bindings.addDraft(channels, 'platform-model')
    bindings.drafts.value[0]!.upstream_model = 'replacement-alias'

    await bindings.sync('platform-model')

    expect(persisted).toHaveLength(1)
    expect(persisted[0]).toMatchObject({ channel_id: 1, upstream_model: 'replacement-alias' })
    expect(bindings.hasChanges()).toBe(false)
  })

  it('allows an unbound draft but blocks publication without an enabled channel binding', () => {
    const bindings = useModelBindings()
    bindings.startNew()
    expect(bindings.validate([], false).error).toBe('')
    expect(bindings.validate([], true).error).not.toBe('')
    bindings.addDraft(channels, 'platform-model')
    expect(bindings.validate(channels, true).availableEnabledCount).toBe(1)
    bindings.drafts.value[0]!.enabled = false
    expect(bindings.validate(channels, true).error).not.toBe('')
    bindings.drafts.value[0]!.enabled = true
    expect(bindings.validate(channels.map(row => ({ ...row, status: 'disabled' })), true).error).not.toBe('')
  })

  it('does not allow publication through a channel whose provider is unavailable', () => {
    const bindings = useModelBindings()
    bindings.startNew()
    bindings.addDraft(channels, 'platform-model')

    expect(bindings.validate(channels, true, new Set()).error).not.toBe('')
    expect(bindings.validate(channels, true, new Set([1])).availableEnabledCount).toBe(1)
  })

  it('rejects duplicate channels, missing aliases and invalid purchase prices', () => {
    const bindings = useModelBindings()
    bindings.startNew()
    bindings.addDraft(channels, 'platform-model')
    bindings.addDraft(channels, 'platform-model')
    bindings.drafts.value[1]!.channel_id = bindings.drafts.value[0]!.channel_id
    expect(bindings.validate(channels, false).error).not.toBe('')
    bindings.removeDraft(1)
    bindings.drafts.value[0]!.upstream_model = ' '
    expect(bindings.validate(channels, false).error).not.toBe('')
    bindings.drafts.value[0]!.upstream_model = 'valid-alias'
    for (const value of [-0.000001, Number.NaN, Number.POSITIVE_INFINITY]) {
      bindings.drafts.value[0]!.input_cost = value
      expect(bindings.validate(channels, false).error).not.toBe('')
    }
  })

  it('marks a failed binding read as unknown rather than a successfully loaded empty model', async () => {
    vi.mocked(supplyApi.mappings).mockRejectedValue(new Error('mapping lookup failed'))
    const bindings = useModelBindings()

    expect(await bindings.loadModel(channels, 'platform-model')).toBe(false)

    expect(bindings.ready.value).toBe(false)
    expect(bindings.modelLoaded.value).toBe(false)
    expect(bindings.error.value).toContain('mapping lookup failed')
  })

  it('ignores an old binding response after opening a new draft', async () => {
    let finish!: (value: { items: ChannelModel[]; total: number; page: number; page_size: number }) => void
    vi.mocked(supplyApi.mappings).mockReturnValue(new Promise(resolve => { finish = resolve }))
    const bindings = useModelBindings()
    const pending = bindings.loadModel([channels[0]!], 'platform-model')
    bindings.startNew()
    bindings.addDraft(channels, 'new-model')

    finish({ items: [mapping(1)], total: 1, page: 1, page_size: 1 })
    await pending

    expect(bindings.drafts.value).toHaveLength(1)
    expect(bindings.drafts.value[0]!.platform_model).toBe('new-model')
    expect(bindings.drafts.value[0]!.id).toBeUndefined()
  })
})
