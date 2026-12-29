import { Call } from '@wailsio/runtime'

const browserTimeZone = () => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || ''
  } catch {
    return ''
  }
}

export type LogPlatform = 'claude' | 'codex' | 'gemini' | 'gpt-image'

export type RequestLog = {
  id: number
  platform: LogPlatform | ''
  model: string
  requested_model?: string
  response_model?: string
  relay_key_name?: string
  provider: string
  http_code: number
  input_tokens: number
  output_tokens: number
  cache_create_tokens: number
  cache_read_tokens: number
  reasoning_tokens: number
  is_stream?: boolean | number
  duration_sec?: number
  first_token_duration_sec?: number
  client_ip?: string
  created_at: string
  total_cost?: number
  official_cost?: number
  input_cost?: number
  output_cost?: number
  cache_create_cost?: number
  cache_read_cost?: number
  ephemeral_5m_cost?: number
  ephemeral_1h_cost?: number
  has_pricing?: boolean
  status?: 'processing' | 'completed' | string
  error_message?: string  // 失败请求的错误摘要（成功请求为空）
  relay_key_id?: string   // 使用的 relay key
  is_degraded?: boolean | number  // 降智标记
  resend_count?: number   // 重发次数
}

type RequestLogQuery = {
  platform?: LogPlatform | ''
  provider?: string
  limit?: number
}

export const fetchRequestLogs = async (query: RequestLogQuery = {}): Promise<RequestLog[]> => {
  const platform = query.platform ?? ''
  const provider = query.provider ?? ''
  const limit = query.limit ?? 100
  return Call.ByName('codeswitch/services.LogService.ListRequestLogs', platform, provider, limit, browserTimeZone())
}

export const fetchLogProviders = async (platform: LogPlatform | '' = ''): Promise<string[]> => {
  return Call.ByName('codeswitch/services.LogService.ListProviders', platform)
}

export type LogStatsSeries = {
  unpriced_requests: number
  day: string
  total_requests: number
  input_tokens: number
  output_tokens: number
  reasoning_tokens: number
  cache_create_tokens: number
  cache_read_tokens: number
  total_cost: number
}

export type LogStats = {
  unpriced_requests: number
  total_requests: number
  input_tokens: number
  output_tokens: number
  reasoning_tokens: number
  cache_create_tokens: number
  cache_read_tokens: number
  cost_total: number
  official_cost_total?: number
  cost_input: number
  cost_output: number
  cost_cache_create: number
  cost_cache_read: number
  series: LogStatsSeries[]
}

export const fetchLogStats = async (platform: LogPlatform | '' = ''): Promise<LogStats> => {
  return Call.ByName('codeswitch/services.LogService.StatsSince', platform, browserTimeZone())
}

export const fetchCostSince = async (start: string, platform: LogPlatform | '' = ''): Promise<number> => {
  return Call.ByName('codeswitch/services.LogService.CostSince', start, platform, browserTimeZone())
}

export type ProviderDailyStat = {
  unpriced_requests: number
  provider: string
  total_requests: number
  successful_requests: number
  failed_requests: number
  success_rate: number
  input_tokens: number
  output_tokens: number
  reasoning_tokens: number
  cache_create_tokens: number
  cache_read_tokens: number
  cost_total: number
  official_cost_total?: number
}

export const fetchProviderDailyStats = async (
  platform: LogPlatform | '' = '',
): Promise<ProviderDailyStat[]> => {
  return Call.ByName('codeswitch/services.LogService.ProviderDailyStats', platform, browserTimeZone())
}

export type HeatmapStat = {
  day: string
  total_requests: number
  input_tokens: number
  output_tokens: number
  reasoning_tokens: number
  total_cost: number
}

export const fetchHeatmapStats = async (days: number): Promise<HeatmapStat[]> => {
  const range = Number.isFinite(days) && days > 0 ? Math.floor(days) : 30
  return Call.ByName('codeswitch/services.LogService.HeatmapStats', range, browserTimeZone())
}

export type RequestLogMaintenanceInfo = {
  retention_days: number
  total_rows: number
  expired_rows: number
  oldest_created_at: string
  newest_created_at: string
  cutoff: string
  database_path: string
  database_size_bytes: number
  wal_size_bytes: number
  shm_size_bytes: number
  manual_vacuum_recommended: boolean
}

export type RequestLogCleanupResult = {
  retention_days: number
  cutoff: string
  deleted_rows: number
  database_path: string
  database_size_bytes: number
  wal_size_bytes: number
  manual_vacuum_recommended: boolean
}

export const fetchRequestLogMaintenanceInfo = async (
  retentionDays = 0,
): Promise<RequestLogMaintenanceInfo> => {
  return Call.ByName('codeswitch/services.LogService.GetRequestLogMaintenanceInfo', retentionDays)
}

export const cleanupRequestLogs = async (
  retentionDays = 0,
): Promise<RequestLogCleanupResult> => {
  return Call.ByName('codeswitch/services.LogService.CleanupRequestLogs', retentionDays)
}

export const fetchRequestLogRetentionDays = async (): Promise<number> => {
  return Call.ByName('codeswitch/services.LogService.GetRequestLogRetentionDays')
}

export const saveRequestLogRetentionDays = async (days: number): Promise<void> => {
  return Call.ByName('codeswitch/services.LogService.SetRequestLogRetentionDays', days)
}
