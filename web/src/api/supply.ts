import { api, type Page } from '@/api/http'

export type ProviderStatus = 'active' | 'paused'
export type ChannelStatus = 'enabled' | 'disabled' | 'auto_disabled'
export type SaleStatus = 'on' | 'off'

export const protocolOptions = [
  { value: 'chat_completions', label: 'Chat Completions' },
  { value: 'anthropic_messages', label: 'Anthropic Messages' },
  { value: 'responses', label: 'Responses' },
] as const

export function protocolLabel(protocol?: string): string {
  const value = protocol || 'chat_completions'
  return protocolOptions.find(option => option.value === value)?.label ?? value
}

export interface Provider {
  id: number
  code: string
  name: string
  adapter: string
  protocol: string
  website: string | null
  balance: number | null
  status: ProviderStatus
  remark: string | null
  channel_count: number
  created_at: string
  updated_at: string
}

export interface ProviderInput {
  code: string
  name: string
  adapter: string
  protocol: string
  website: string | null
  status: ProviderStatus
  remark: string | null
}

export interface Channel {
  id: number
  name: string
  provider_id: number
  /** An empty value inherits the provider's default protocol. */
  protocol: string
  base_url: string
  weight: number
  priority: number
  timeout_ms: number
  rate_limit_rpm: number | null
  extra_headers: Record<string, string> | null
  status: ChannelStatus
  created_at: string
  updated_at: string
}

export interface ChannelInput {
  name: string
  provider_id: number
  /** An empty value inherits the provider's default protocol. */
  protocol: string
  base_url: string
  /** Write-only. An empty value preserves the existing key on update. */
  api_key: string
  weight: number
  priority: number
  timeout_ms: number
  rate_limit_rpm: number | null
  extra_headers: Record<string, string> | null
  status: ChannelStatus
}

export interface ChannelTestResult {
  ok: boolean
  latency_ms: number
  error?: string
}

export interface PlatformModel {
  model: string
  input_sale: number
  output_sale: number
  input_cost: number
  output_cost: number
  description: string | null
  status: SaleStatus
  updated_at: string
}

export interface ModelInput {
  model: string
  input_sale: number
  output_sale: number
  description: string | null
  status: SaleStatus
}

export type ModelWriteResult = Pick<PlatformModel, 'model' | 'input_sale' | 'output_sale' | 'status'>

export interface ChannelModel {
  id: number
  channel_id: number
  platform_model: string
  upstream_model: string
  input_cost: number
  output_cost: number
  enabled: boolean
}

export interface ChannelModelInput {
  channel_id: number
  platform_model: string
  upstream_model: string
  input_cost: number
  output_cost: number
  enabled: boolean
}

export interface PriceRuleInput {
  model_name: string
  label: string | null
  /** UTC wall-clock time, HH:mm. End before start crosses midnight. */
  start_time: string
  end_time: string
  /** ISO weekdays 1–7; an empty array means every day. */
  weekdays: number[]
  sale_multiplier: number
  cost_multiplier: number
  /** RFC3339 timestamps, or null for an unbounded range. */
  effective_from: string | null
  effective_to: string | null
  status: SaleStatus
}

export interface PriceRule extends PriceRuleInput {
  id: number
}

// GET /price-rules currently serializes the Go repo struct without JSON tags.
interface PascalPriceRule {
  ID: number
  ModelName: string
  Label: string | null
  StartTime: string
  EndTime: string
  Weekdays: number[] | null
  SaleMultiplier: number
  CostMultiplier: number
  EffectiveFrom: string | null
  EffectiveTo: string | null
  Status: SaleStatus
}

type PriceRuleResponse = PascalPriceRule | PriceRule

function wallClockTime(value: string): string {
  const match = /(?:T|^)(\d{2}:\d{2})/.exec(value)
  return match?.[1] ?? value
}

export function normalizePriceRule(row: PriceRuleResponse): PriceRule {
  if ('ID' in row) {
    return {
      id: row.ID,
      model_name: row.ModelName,
      label: row.Label,
      start_time: wallClockTime(row.StartTime),
      end_time: wallClockTime(row.EndTime),
      weekdays: row.Weekdays ?? [],
      sale_multiplier: row.SaleMultiplier,
      cost_multiplier: row.CostMultiplier,
      effective_from: row.EffectiveFrom,
      effective_to: row.EffectiveTo,
      status: row.Status,
    }
  }
  return {
    ...row,
    start_time: wallClockTime(row.start_time),
    end_time: wallClockTime(row.end_time),
    weekdays: row.weekdays ?? [],
  }
}

function ruleBody(input: PriceRuleInput): PriceRuleInput {
  return {
    model_name: input.model_name,
    label: input.label,
    start_time: wallClockTime(input.start_time),
    end_time: wallClockTime(input.end_time),
    weekdays: [...input.weekdays],
    sale_multiplier: input.sale_multiplier,
    cost_multiplier: input.cost_multiplier,
    effective_from: input.effective_from,
    effective_to: input.effective_to,
    status: input.status,
  }
}

const root = '/api/admin'

export const supplyApi = {
  // These endpoints return the full list; filtering stays in the view.
  providers: () => api.get<Page<Provider>>(`${root}/providers`),
  // GET /providers/:id serializes channel_count as 0 (detail route has no
  // join); the edit form never reads that column.
  provider: (id: number) => api.get<Provider>(`${root}/providers/${id}`),
  createProvider: (input: ProviderInput) => api.post<Provider>(`${root}/providers`, input),
  updateProvider: (id: number, input: ProviderInput) => api.put<Provider>(`${root}/providers/${id}`, input),
  pauseProvider: (id: number) => api.delete<Provider>(`${root}/providers/${id}?action=pause`),
  deleteProvider: (id: number) => api.delete(`${root}/providers/${id}`),

  channels: () => api.get<Page<Channel>>(`${root}/channels`),
  // GET /channels/:id never carries the api_key (write-only); the edit form
  // leaves it blank to preserve the stored key.
  channel: (id: number) => api.get<Channel>(`${root}/channels/${id}`),
  createChannel: (input: ChannelInput) => api.post<Channel>(`${root}/channels`, input),
  updateChannel: (id: number, input: ChannelInput) => api.put<Channel>(`${root}/channels/${id}`, input),
  deleteChannel: (id: number) => api.delete(`${root}/channels/${id}`),
  enableChannel: (id: number) => api.post<Channel>(`${root}/channels/${id}/enable`),
  testChannel: (id: number) => api.post<ChannelTestResult>(`${root}/channels/${id}/test`),

  models: () => api.get<Page<PlatformModel>>(`${root}/models`),
  createModel: (input: ModelInput) => api.post<ModelWriteResult>(`${root}/models`, input),
  updateModel: (model: string, input: ModelInput) => api.put<ModelWriteResult>(`${root}/models/${encodeURIComponent(model)}`, input),
  deleteModel: (model: string) => api.delete(`${root}/models/${encodeURIComponent(model)}`),

  mappings: (channelID: number) => api.get<Page<ChannelModel>>(`${root}/channel-models`, { channel_id: channelID }),
  createMapping: (input: ChannelModelInput) => api.post<{ id: number }>(`${root}/channel-models`, input),
  updateMapping: (id: number, input: ChannelModelInput) => api.put<Pick<ChannelModel, 'id' | 'enabled' | 'upstream_model'>>(`${root}/channel-models/${id}`, input),
  deleteMapping: (id: number) => api.delete<void>(`${root}/channel-models/${id}`),

  prices: () => api.get<Page<PlatformModel>>(`${root}/prices`),
  putPrices: (rows: ModelInput[]) => api.put<{ updated: string[] }>(`${root}/prices`, rows),
  rules: async (): Promise<Page<PriceRule>> => {
    const page = await api.get<Page<PriceRuleResponse>>(`${root}/price-rules`)
    return { ...page, items: page.items.map(normalizePriceRule) }
  },
  createRule: (input: PriceRuleInput) => api.post<{ id: number }>(`${root}/price-rules`, ruleBody(input)),
  updateRule: (id: number, input: PriceRuleInput) => api.put(`${root}/price-rules/${id}`, ruleBody(input)),
  deleteRule: (id: number) => api.delete(`${root}/price-rules/${id}`),
}
