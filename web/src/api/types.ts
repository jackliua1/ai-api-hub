export interface Page<T> {
  items: T[]
  total: number
  page: number
  page_size: number
}

export interface Profile {
  id: number
  username: string
  role: 'admin' | 'user' | string
  status: string
  balance: number
  email: string | null
  created_at: string
  last_login_at: string | null
  low_balance: boolean | null
  available_tokens: number | null
  frozen: number | null
  arrears: boolean | null
}

export interface ApiKey {
  id: number
  name: string | null
  key_prefix: string
  status: string
  rate_limit_rpm: number | null
  concurrency_limit: number | null
  daily_spend_limit: number | null
  allowed_models: string[] | null
  ip_whitelist: string[] | null
  expires_at: string | null
  last_used_at: string | null
  created_at: string
}

export interface IssueKeyInput {
  name?: string | null
  concurrency_limit?: number | null
  rate_limit_rpm?: number | null
  daily_spend_limit?: number | null
  allowed_models?: string[] | null
  ip_whitelist?: string[] | null
  expires_at?: string | null
}

export interface UpdateKeyInput {
  name: string | null
  status: string
  concurrency_limit: number | null
  rate_limit_rpm: number | null
  daily_spend_limit: number | null
  allowed_models: string[] | null
  ip_whitelist: string[] | null
  expires_at: string | null
}

export interface IssuedKey extends ApiKey {
  key: string
}

export interface UserOrder {
  id: number
  order_no: string
  amount: number
  payment_method: string
  status: string
  proof_image_url: string | null
  contact_remark: string | null
  reject_reason: string | null
  confirmed_at: string | null
  created_at: string
}

export interface UserTransaction {
  id: number
  type: string
  amount: number
  balance_after: number
  remark: string | null
  order_id: number | null
  order_no: string | null
  usage_log_id: number | null
  request_id: string | null
  created_at: string
}

export interface UserUsageRow {
  date?: string | null
  model?: string | null
  api_key_id?: number | null
  key_prefix?: string | null
  key_name?: string | null
  calls: number
  failed_calls: number
  prompt_tokens: number
  completion_tokens: number
  total_tokens: number
  cost: number
}

export interface UserRequestRow {
  request_id: string
  created_at: string
  model: string
  prompt_tokens: number
  completion_tokens: number
  total_tokens: number
  price_multiplier: number
  rule_label: string | null
  cost: number
  status: string
  settlement: string | null
  retry_count: number
  api_key_id: number | null
  key_prefix: string | null
  key_name: string | null
  latency_ms: number
}

export interface PublicPriceRule {
  id: number
  model: string
  label: string
  start_time: string
  end_time: string
  weekdays: number[] | null
  sale_multiplier: number
  effective_from: string | null
  effective_to: string | null
  status: string
}

export interface PublicPrice {
  model: string
  description: string | null
  input_sale: number
  output_sale: number
  status: string
  price_multiplier: number
  rules: PublicPriceRule[]
}

export interface PublicStatus {
  availability_24h: number
  active_rules: Array<{
    model: string
    label: string
    sale_multiplier: number
  }>
}

export interface PublicAnnouncement {
  id: number
  title: string
  content: string
  level: string
  published_at: string | null
}
