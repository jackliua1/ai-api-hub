import { ref, shallowRef } from 'vue'
import type { Channel, ChannelModel, ChannelModelInput } from '@/api/supply'
import { supplyApi } from '@/api/supply'
import { errorMessage } from '@/utils/format'

export interface ModelBindingDraft extends ChannelModelInput {
  /** Stable client key for rows that have not been persisted yet. */
  key: string
  id?: number
}

export interface BindingValidation {
  error: string
  availableEnabledCount: number
  totalCount: number
}

export interface BindingSyncProgress {
  created: number[]
  updated: number[]
  deleted: number[]
}

export class ModelBindingSyncError extends Error {
  constructor(
    message: string,
    public readonly operation: 'create' | 'update' | 'delete',
    public readonly progress: BindingSyncProgress,
  ) {
    super(message)
    this.name = 'ModelBindingSyncError'
  }
}

async function findPersistedMapping(input: ChannelModelInput): Promise<ChannelModel | undefined> {
  try {
    const page = await supplyApi.mappings(input.channel_id)
    return page.items.find(row => sameInput(input, row))
  } catch {
    return undefined
  }
}

function rowInput(row: ModelBindingDraft, platformModel: string): ChannelModelInput {
  return {
    channel_id: row.channel_id,
    platform_model: platformModel.trim(),
    upstream_model: row.upstream_model.trim(),
    input_cost: row.input_cost,
    output_cost: row.output_cost,
    enabled: row.enabled,
  }
}

function sameInput(left: ChannelModelInput, right: ChannelModelInput) {
  return left.channel_id === right.channel_id
    && left.platform_model === right.platform_model
    && left.upstream_model.trim() === right.upstream_model.trim()
    && left.input_cost === right.input_cost
    && left.output_cost === right.output_cost
    && left.enabled === right.enabled
}

function draftFrom(row: ChannelModel): ModelBindingDraft {
  return { ...row, key: `mapping:${row.id}` }
}

/**
 * Typed model-to-channel binding state. It deliberately keeps the persisted
 * baseline separate from editable drafts so a failed multi-request save can
 * retry only the operations that did not complete.
 */
export function useModelBindings() {
  const drafts = ref<ModelBindingDraft[]>([])
  const allRows = shallowRef<ChannelModel[]>([])
  const loading = ref(false)
  const error = ref('')
  const ready = ref(false)
  const modelLoaded = ref(false)

  let sequence = 0
  let keySequence = 0
  let baseline = new Map<number, ChannelModel>()
  const removedDrafts = new Map<number, ModelBindingDraft>()
  const defaultAliases = new Map<number, string>()

  function resetDrafts() {
    drafts.value = []
    baseline = new Map()
    removedDrafts.clear()
    defaultAliases.clear()
    modelLoaded.value = false
  }

  function startNew() {
    sequence++
    loading.value = false
    error.value = ''
    ready.value = true
    resetDrafts()
    modelLoaded.value = true
  }

  function setLoadError(message: string) {
    sequence++
    loading.value = false
    ready.value = false
    modelLoaded.value = false
    error.value = message
  }

  async function loadAll(channels: Channel[]): Promise<boolean> {
    const current = ++sequence
    loading.value = true
    error.value = ''
    ready.value = false
    if (!channels.length) {
      if (current !== sequence) return false
      allRows.value = []
      loading.value = false
      ready.value = true
      return true
    }

    const results = await Promise.all(channels.map(async channel => {
      try {
        const page = await supplyApi.mappings(channel.id)
        return { channel, items: page.items, cause: undefined as unknown }
      } catch (cause) {
        return { channel, items: [] as ChannelModel[], cause }
      }
    }))
    if (current !== sequence) return false

    allRows.value = results.flatMap(result => result.items)
    const failed = results.filter(result => result.cause !== undefined)
    if (failed.length) {
      error.value = failed.map(result => `${result.channel.name}：${errorMessage(result.cause)}`).join('；')
      loading.value = false
      ready.value = false
      return false
    }
    loading.value = false
    ready.value = true
    return true
  }

  async function loadModel(channels: Channel[], platformModel: string): Promise<boolean> {
    resetDrafts()
    const loaded = await loadAll(channels)
    if (!loaded) return false
    const rows = allRows.value.filter(row => row.platform_model === platformModel)
    drafts.value = rows.map(draftFrom)
    baseline = new Map(rows.map(row => [row.id, { ...row }]))
    modelLoaded.value = true
    return true
  }

  function newDraft(channelId: number, platformModel: string): ModelBindingDraft {
    const model = platformModel.trim()
    defaultAliases.set(channelId, model)
    return {
      key: `new:${++keySequence}`,
      channel_id: channelId,
      platform_model: model,
      upstream_model: model,
      input_cost: 0,
      output_cost: 0,
      enabled: true,
    }
  }

  /** Only aliases that have never been edited follow the platform model name. */
  function updatePlatformModel(platformModel: string) {
    const model = platformModel.trim()
    for (const row of [...drafts.value, ...removedDrafts.values()]) {
      row.platform_model = model
      const previousDefault = defaultAliases.get(row.channel_id)
      if (previousDefault === undefined) continue
      if (row.upstream_model === previousDefault) {
        row.upstream_model = model
        defaultAliases.set(row.channel_id, model)
      } else {
        defaultAliases.delete(row.channel_id)
      }
    }
  }

  function setUpstreamModel(row: ModelBindingDraft, upstreamModel: string) {
    defaultAliases.delete(row.channel_id)
    row.upstream_model = upstreamModel
  }

  /** Keep row identity and edits when channels are retained or reselected. */
  function reconcileSelection(channelIds: readonly number[], platformModel: string) {
    const selected = new Set(channelIds.map(Number).filter(Number.isFinite))
    const current = new Map(drafts.value.map(row => [row.channel_id, row]))
    for (const row of drafts.value) {
      if (!selected.has(row.channel_id)) removedDrafts.set(row.channel_id, row)
    }
    drafts.value = [...selected].map(channelId => {
      const row = current.get(channelId) ?? removedDrafts.get(channelId) ?? newDraft(channelId, platformModel)
      removedDrafts.delete(channelId)
      return row
    })
    updatePlatformModel(platformModel)
  }

  function addDraft(channels: Channel[], platformModel: string) {
    const used = new Set(drafts.value.map(row => row.channel_id))
    const preferred = channels.find(channel => channel.status === 'enabled' && !used.has(channel.id))
      ?? channels.find(channel => !used.has(channel.id))
    drafts.value.push(newDraft(preferred?.id ?? 0, platformModel))
  }

  function removeDraft(index: number) {
    const [row] = drafts.value.splice(index, 1)
    if (row) removedDrafts.set(row.channel_id, row)
  }

  function validate(channels: Channel[], requireAvailable: boolean, availableChannelIds?: ReadonlySet<number>): BindingValidation {
    const channelById = new Map(channels.map(channel => [channel.id, channel]))
    const seen = new Set<number>()
    let availableEnabledCount = 0
    let errorText = ''

    for (const row of drafts.value) {
      if (!row.channel_id || !channelById.has(row.channel_id)) {
        errorText = '每条渠道绑定都必须选择仍存在的渠道'
        break
      }
      if (seen.has(row.channel_id)) {
        errorText = '同一平台模型不能重复绑定同一渠道'
        break
      }
      seen.add(row.channel_id)
      if (!row.upstream_model.trim()) {
        errorText = '请填写每条绑定的上游模型名'
        break
      }
      if (!Number.isFinite(row.input_cost) || row.input_cost < 0 || !Number.isFinite(row.output_cost) || row.output_cost < 0) {
        errorText = '渠道进价必须是非负有限金额'
        break
      }
      if (row.enabled && (availableChannelIds?.has(row.channel_id) ?? channelById.get(row.channel_id)?.status === 'enabled')) availableEnabledCount++
    }

    if (!errorText && requireAvailable && availableEnabledCount === 0) {
      errorText = channels.length
        ? '模型上架至少需要一条绑定已启用且所属渠道已启用'
        : '当前没有可用渠道，模型只能先保存为下架草稿'
    }
    return { error: errorText, availableEnabledCount, totalCount: drafts.value.length }
  }

  function hasChanges() {
    const currentIds = new Set<number>()
    for (const row of drafts.value) {
      if (row.id == null) return true
      currentIds.add(row.id)
      const previous = baseline.get(row.id)
      if (!previous || !sameInput(rowInput(row, previous.platform_model), previous)) return true
    }
    return [...baseline.keys()].some(id => !currentIds.has(id))
  }

  function costEnvelope() {
    let input = 0
    let output = 0
    for (const row of drafts.value) {
      input = Math.max(input, row.input_cost)
      output = Math.max(output, row.output_cost)
    }
    for (const row of baseline.values()) {
      input = Math.max(input, row.input_cost)
      output = Math.max(output, row.output_cost)
    }
    return { input, output }
  }

  function desiredCostEnvelope() {
    let input = 0
    let output = 0
    for (const row of drafts.value) {
      input = Math.max(input, row.input_cost)
      output = Math.max(output, row.output_cost)
    }
    return { input, output }
  }

  async function sync(platformModel: string): Promise<BindingSyncProgress> {
    const progress: BindingSyncProgress = { created: [], updated: [], deleted: [] }
    const baselineBefore = new Map(baseline)
    const claimedIds = new Set<number>()

    // A removed row followed by a new row for the same channel should reuse
    // the existing mapping id. This avoids a unique-key collision and keeps
    // the operation retryable without posting a duplicate mapping.
    for (const row of drafts.value) {
      if (row.id != null) {
        claimedIds.add(row.id)
        continue
      }
      const reusable = [...baselineBefore.values()].find(previous => previous.channel_id === row.channel_id && !claimedIds.has(previous.id))
      if (reusable) {
        row.id = reusable.id
        row.key = `mapping:${reusable.id}`
        claimedIds.add(reusable.id)
      }
    }

    const desiredIds = new Set<number>()
    for (const row of drafts.value) {
      const input = rowInput(row, platformModel)
      if (row.id == null) {
        try {
          const result = await supplyApi.createMapping(input)
          row.id = result.id
          row.key = `mapping:${result.id}`
          desiredIds.add(result.id)
          baseline.set(result.id, { id: result.id, ...input })
          progress.created.push(result.id)
        } catch (cause) {
          const persisted = await findPersistedMapping(input)
          if (persisted) {
            row.id = persisted.id
            row.key = `mapping:${persisted.id}`
            desiredIds.add(persisted.id)
            baseline.set(persisted.id, { ...persisted })
            progress.created.push(persisted.id)
            continue
          }
          throw new ModelBindingSyncError(`创建渠道映射失败：${errorMessage(cause)}`, 'create', progress)
        }
        continue
      }

      desiredIds.add(row.id)
      const previous = baselineBefore.get(row.id)
      if (previous && sameInput(input, previous)) continue
      try {
        await supplyApi.updateMapping(row.id, input)
        baseline.set(row.id, { id: row.id, ...input })
        progress.updated.push(row.id)
      } catch (cause) {
        throw new ModelBindingSyncError(`更新渠道映射失败：${errorMessage(cause)}`, 'update', progress)
      }
    }

    for (const [id, previous] of baselineBefore) {
      if (desiredIds.has(id)) continue
      try {
        await supplyApi.deleteMapping(id)
        baseline.delete(id)
        const removed = removedDrafts.get(previous.channel_id)
        if (removed?.id === id) {
          delete removed.id
          removed.key = `new:${++keySequence}`
        }
        progress.deleted.push(id)
      } catch (cause) {
        throw new ModelBindingSyncError(`删除渠道映射失败：${errorMessage(cause)}`, 'delete', progress)
      }
    }
    return progress
  }

  return {
    drafts,
    allRows,
    loading,
    error,
    ready,
    modelLoaded,
    resetDrafts,
    startNew,
    setLoadError,
    loadAll,
    loadModel,
    reconcileSelection,
    updatePlatformModel,
    setUpstreamModel,
    addDraft,
    removeDraft,
    validate,
    hasChanges,
    costEnvelope,
    desiredCostEnvelope,
    sync,
  }
}
