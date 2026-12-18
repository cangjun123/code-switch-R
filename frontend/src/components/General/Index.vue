<script setup lang="ts">
import { ref, onMounted, computed } from 'vue'
import { Call } from '@wailsio/runtime'
import ListItem from '../Setting/ListRow.vue'
import LanguageSwitcher from '../Setting/LanguageSwitcher.vue'
import ThemeSetting from '../Setting/ThemeSetting.vue'
import SecuritySettings from '../Setting/SecuritySettings.vue'
import CollapsibleSection from '../common/CollapsibleSection.vue'
import { fetchAppSettings, saveAppSettings, type AppSettings } from '../../services/appSettings'
import { getBlacklistSettings, updateBlacklistSettings, getLevelBlacklistEnabled, setLevelBlacklistEnabled, getBlacklistEnabled, setBlacklistEnabled } from '../../services/settings'
import {
  exportCodeSwitchBackup,
  parseCodeSwitchBackup,
  importCodeSwitchBackup,
  type BackupImportMode,
  type BackupPreviewSummary,
  type CodeSwitchBackupBundle,
} from '../../services/configBackup'
import { showToast } from '../../utils/toast'
import { useI18n } from 'vue-i18n'
import { extractErrorMessage } from '../../utils/error'

const { t, locale } = useI18n()
const zh = computed(() => locale.value.startsWith('zh'))
const label = (key: string) => t('components.general.label.' + key)
// 从 localStorage 读取缓存值作为初始值，避免加载时的视觉闪烁
const getCachedValue = (key: string, defaultValue: boolean): boolean => {
  const cached = localStorage.getItem(`app-settings-${key}`)
  return cached !== null ? cached === 'true' : defaultValue
}
const getCachedNumber = (key: string, defaultValue: number): number => {
  const cached = localStorage.getItem(`app-settings-${key}`)
  if (cached === null) return defaultValue
  const parsed = Number(cached)
  return Number.isFinite(parsed) ? parsed : defaultValue
}
const getCachedString = (key: string, defaultValue: string): string => {
  const cached = localStorage.getItem(`app-settings-${key}`)
  return cached !== null ? cached : defaultValue
}
const DEFAULT_NOTIFICATION_WEBHOOK_HEADERS = '{\n  "Content-Type": "application/json"\n}'
const DEFAULT_NOTIFICATION_WEBHOOK_BODY = '{\n  "message": "{content}",\n  "title": "{title}"\n}'
const notificationWebhookHeadersPlaceholder = DEFAULT_NOTIFICATION_WEBHOOK_HEADERS
const notificationWebhookBodyPlaceholder = '{\n  "topic": "alex-starrail",\n  "message": "{content}",\n  "title": "{title}",\n  "priority": 4,\n  "tags": ["white_check_mark"]\n}'
const heatmapEnabled = ref(getCachedValue('heatmap', true))
const homeTitleVisible = ref(getCachedValue('homeTitle', true))
const autoStartEnabled = ref(getCachedValue('autoStart', false))
const autoConnectivityTestEnabled = ref(getCachedValue('autoConnectivityTest', false))
const switchNotifyEnabled = ref(getCachedValue('switchNotify', true)) // 切换通知开关
const roundRobinEnabled = ref(getCachedValue('roundRobin', false))    // 同 Level 轮询开关
const autoUpdateEnabled = ref(getCachedValue('autoUpdate', true))     // 自动更新开关
const codexPreflightModelGuardEnabled = ref(getCachedValue('codexPreflightModelGuardEnabled', true))
const codexSentinelEnabled = ref(getCachedValue('codexSentinelEnabled', true))
const codexSentinelTriggerCount = ref(getCachedNumber('codexSentinelTriggerCount', 2))
const codexSentinelAutoQuarantine = ref(getCachedValue('codexSentinelAutoQuarantine', true))
const codexSentinelQuarantineMinutes = ref(getCachedNumber('codexSentinelQuarantineMinutes', 60))
const cacheCodexGuardSettings = () => {
  localStorage.setItem('app-settings-codexPreflightModelGuardEnabled', String(codexPreflightModelGuardEnabled.value))
  localStorage.setItem('app-settings-codexSentinelEnabled', String(codexSentinelEnabled.value))
  localStorage.setItem('app-settings-codexSentinelTriggerCount', String(codexSentinelTriggerCount.value))
  localStorage.setItem('app-settings-codexSentinelAutoQuarantine', String(codexSentinelAutoQuarantine.value))
  localStorage.setItem('app-settings-codexSentinelQuarantineMinutes', String(codexSentinelQuarantineMinutes.value))
}
const codexTraceEnabled = ref(getCachedValue('codexTrace', false))                        // Codex 请求链路追踪开关
const logRefreshIntervalSec = ref(getCachedNumber('logRefreshIntervalSec', 30)) // 日志页默认轮询间隔（秒）
const logFastRefreshIntervalSec = ref(getCachedNumber('logFastRefreshIntervalSec', 3)) // 日志页有活动请求时的快轮询间隔（秒）
const notificationWebhookUrl = ref(getCachedString('notificationWebhookUrl', ''))
const notificationWebhookMethod = ref(getCachedString('notificationWebhookMethod', 'POST'))
const notificationWebhookHeaders = ref(getCachedString('notificationWebhookHeaders', DEFAULT_NOTIFICATION_WEBHOOK_HEADERS))
const notificationWebhookBody = ref(getCachedString('notificationWebhookBody', DEFAULT_NOTIFICATION_WEBHOOK_BODY))
const budgetTotal = ref(getCachedNumber('budgetTotal', 0))
const budgetUsedAdjustment = ref(getCachedNumber('budgetUsedAdjustment', 0))
const budgetForecastMethod = ref(getCachedString('budgetForecastMethod', 'cycle'))
const budgetCycleEnabled = ref(getCachedValue('budgetCycleEnabled', false))
const budgetCycleMode = ref(getCachedString('budgetCycleMode', 'daily'))
const budgetRefreshTime = ref(getCachedString('budgetRefreshTime', '00:00'))
const budgetRefreshDay = ref(getCachedNumber('budgetRefreshDay', 1))
const budgetShowCountdown = ref(getCachedValue('budgetShowCountdown', false))
const budgetShowForecast = ref(getCachedValue('budgetShowForecast', false))
const budgetTotalCodex = ref(getCachedNumber('budgetTotalCodex', 0))
const budgetUsedAdjustmentCodex = ref(getCachedNumber('budgetUsedAdjustmentCodex', 0))
const budgetForecastMethodCodex = ref(getCachedString('budgetForecastMethodCodex', 'cycle'))
const budgetCycleEnabledCodex = ref(getCachedValue('budgetCycleEnabledCodex', false))
const budgetCycleModeCodex = ref(getCachedString('budgetCycleModeCodex', 'daily'))
const budgetRefreshTimeCodex = ref(getCachedString('budgetRefreshTimeCodex', '00:00'))
const budgetRefreshDayCodex = ref(getCachedNumber('budgetRefreshDayCodex', 1))
const budgetShowCountdownCodex = ref(getCachedValue('budgetShowCountdownCodex', false))
const budgetShowForecastCodex = ref(getCachedValue('budgetShowForecastCodex', false))
const settingsLoading = ref(true)
const saveBusy = ref(false)
const testingWebhookNotification = ref(false)

// 拉黑配置相关状态
const blacklistEnabled = ref(false)  // 拉黑功能总开关
const blacklistThreshold = ref(3)
const blacklistDuration = ref(30)
const levelBlacklistEnabled = ref(false)
const blacklistLoading = ref(false)
const blacklistSaving = ref(false)

// 原生配置导入导出（备份与恢复）状态
const backupExporting = ref(false)
const backupImporting = ref(false)
const backupMode = ref<BackupImportMode>('merge')
const backupFileInput = ref<HTMLInputElement | null>(null)
const pendingBackupBundle = ref<CodeSwitchBackupBundle | null>(null)
const pendingBackupSummary = ref<BackupPreviewSummary | null>(null)
const pendingBackupFileName = ref('')

const normalizeBudgetForecastMethod = (value: string) => {
  const trimmed = value?.trim()
  if (trimmed === 'cycle' || trimmed === '10m' || trimmed === '1h' || trimmed === 'yesterday' || trimmed === 'last24h') {
    return trimmed
  }
  return 'cycle'
}

const normalizeNotificationWebhookMethod = (value: string) => {
  const method = value?.trim().toUpperCase()
  return ['POST', 'PUT', 'PATCH', 'GET'].includes(method) ? method : 'POST'
}

const loadAppSettings = async () => {
  settingsLoading.value = true
  try {
    const data = await fetchAppSettings()
    heatmapEnabled.value = data?.show_heatmap ?? true
    homeTitleVisible.value = data?.show_home_title ?? true
    budgetTotal.value = Number(data?.budget_total ?? 0)
    budgetUsedAdjustment.value = Number(data?.budget_used_adjustment ?? 0)
    budgetForecastMethod.value = normalizeBudgetForecastMethod(data?.budget_forecast_method ?? 'cycle')
    budgetCycleEnabled.value = data?.budget_cycle_enabled ?? false
    budgetCycleMode.value = data?.budget_cycle_mode === 'weekly' ? 'weekly' : 'daily'
    budgetRefreshTime.value = data?.budget_refresh_time || '00:00'
    budgetRefreshDay.value = Number.isFinite(data?.budget_refresh_day) ? data?.budget_refresh_day : 1
    budgetShowCountdown.value = data?.budget_show_countdown ?? false
    budgetShowForecast.value = data?.budget_show_forecast ?? false
    budgetTotalCodex.value = Number(data?.budget_total_codex ?? 0)
    budgetUsedAdjustmentCodex.value = Number(data?.budget_used_adjustment_codex ?? 0)
    budgetForecastMethodCodex.value = normalizeBudgetForecastMethod(data?.budget_forecast_method_codex ?? 'cycle')
    budgetCycleEnabledCodex.value = data?.budget_cycle_enabled_codex ?? false
    budgetCycleModeCodex.value = data?.budget_cycle_mode_codex === 'weekly' ? 'weekly' : 'daily'
    budgetRefreshTimeCodex.value = data?.budget_refresh_time_codex || '00:00'
    budgetRefreshDayCodex.value = Number.isFinite(data?.budget_refresh_day_codex) ? data?.budget_refresh_day_codex : 1
    budgetShowCountdownCodex.value = data?.budget_show_countdown_codex ?? false
    budgetShowForecastCodex.value = data?.budget_show_forecast_codex ?? false
    autoStartEnabled.value = data?.auto_start ?? false
    autoConnectivityTestEnabled.value = data?.auto_connectivity_test ?? false
    switchNotifyEnabled.value = data?.enable_switch_notify ?? true
    roundRobinEnabled.value = data?.enable_round_robin ?? false
    codexPreflightModelGuardEnabled.value = data?.codex_preflight_model_guard_enabled ?? true
    codexSentinelEnabled.value = data?.codex_sentinel_enabled ?? true
    codexSentinelTriggerCount.value = data?.codex_sentinel_trigger_count ?? 2
    codexSentinelAutoQuarantine.value = data?.codex_sentinel_auto_quarantine ?? true
    codexSentinelQuarantineMinutes.value = data?.codex_sentinel_quarantine_minutes ?? 60
    codexTraceEnabled.value = data?.codex_trace_enabled ?? false
    autoUpdateEnabled.value = data?.auto_update ?? true
    notificationWebhookUrl.value = data?.notification_webhook_url ?? ''
    notificationWebhookMethod.value = normalizeNotificationWebhookMethod(data?.notification_webhook_method ?? 'POST')
    notificationWebhookHeaders.value = data?.notification_webhook_headers || DEFAULT_NOTIFICATION_WEBHOOK_HEADERS
    notificationWebhookBody.value = data?.notification_webhook_body || DEFAULT_NOTIFICATION_WEBHOOK_BODY
    const slowInterval = Number(data?.log_refresh_interval_sec)
    logRefreshIntervalSec.value = slowInterval > 0 ? slowInterval : 30
    const fastInterval = Number(data?.log_fast_refresh_interval_sec)
    logFastRefreshIntervalSec.value = fastInterval > 0 ? fastInterval : 3

    // 缓存到 localStorage，下次打开时直接显示正确状态
    localStorage.setItem('app-settings-heatmap', String(heatmapEnabled.value))
    localStorage.setItem('app-settings-homeTitle', String(homeTitleVisible.value))
    localStorage.setItem('app-settings-budgetTotal', String(budgetTotal.value))
    localStorage.setItem('app-settings-budgetUsedAdjustment', String(budgetUsedAdjustment.value))
    localStorage.setItem('app-settings-budgetForecastMethod', budgetForecastMethod.value)
    localStorage.setItem('app-settings-budgetCycleEnabled', String(budgetCycleEnabled.value))
    localStorage.setItem('app-settings-budgetCycleMode', budgetCycleMode.value)
    localStorage.setItem('app-settings-budgetRefreshTime', budgetRefreshTime.value)
    localStorage.setItem('app-settings-budgetRefreshDay', String(budgetRefreshDay.value))
    localStorage.setItem('app-settings-budgetShowCountdown', String(budgetShowCountdown.value))
    localStorage.setItem('app-settings-budgetShowForecast', String(budgetShowForecast.value))
    localStorage.setItem('app-settings-budgetTotalCodex', String(budgetTotalCodex.value))
    localStorage.setItem('app-settings-budgetUsedAdjustmentCodex', String(budgetUsedAdjustmentCodex.value))
    localStorage.setItem('app-settings-budgetForecastMethodCodex', budgetForecastMethodCodex.value)
    localStorage.setItem('app-settings-budgetCycleEnabledCodex', String(budgetCycleEnabledCodex.value))
    localStorage.setItem('app-settings-budgetCycleModeCodex', budgetCycleModeCodex.value)
    localStorage.setItem('app-settings-budgetRefreshTimeCodex', budgetRefreshTimeCodex.value)
    localStorage.setItem('app-settings-budgetRefreshDayCodex', String(budgetRefreshDayCodex.value))
    localStorage.setItem('app-settings-budgetShowCountdownCodex', String(budgetShowCountdownCodex.value))
    localStorage.setItem('app-settings-budgetShowForecastCodex', String(budgetShowForecastCodex.value))
    localStorage.setItem('app-settings-autoStart', String(autoStartEnabled.value))
    localStorage.setItem('app-settings-autoConnectivityTest', String(autoConnectivityTestEnabled.value))
    localStorage.setItem('app-settings-switchNotify', String(switchNotifyEnabled.value))
    localStorage.setItem('app-settings-roundRobin', String(roundRobinEnabled.value))
    cacheCodexGuardSettings()
    localStorage.setItem('app-settings-codexTrace', String(codexTraceEnabled.value))
    localStorage.setItem('app-settings-autoUpdate', String(autoUpdateEnabled.value))
    localStorage.setItem('app-settings-notificationWebhookUrl', notificationWebhookUrl.value)
    localStorage.setItem('app-settings-notificationWebhookMethod', notificationWebhookMethod.value)
    localStorage.setItem('app-settings-notificationWebhookHeaders', notificationWebhookHeaders.value)
    localStorage.setItem('app-settings-notificationWebhookBody', notificationWebhookBody.value)
    localStorage.setItem('app-settings-logRefreshIntervalSec', String(logRefreshIntervalSec.value))
    localStorage.setItem('app-settings-logFastRefreshIntervalSec', String(logFastRefreshIntervalSec.value))
  } catch (error) {
    console.error('failed to load app settings', error)
    heatmapEnabled.value = true
    homeTitleVisible.value = true
    budgetTotal.value = 0
    budgetUsedAdjustment.value = 0
    budgetForecastMethod.value = 'cycle'
    budgetCycleEnabled.value = false
    budgetCycleMode.value = 'daily'
    budgetRefreshTime.value = '00:00'
    budgetRefreshDay.value = 1
    budgetShowCountdown.value = false
    budgetShowForecast.value = false
    budgetTotalCodex.value = 0
    budgetUsedAdjustmentCodex.value = 0
    budgetForecastMethodCodex.value = 'cycle'
    budgetCycleEnabledCodex.value = false
    budgetCycleModeCodex.value = 'daily'
    budgetRefreshTimeCodex.value = '00:00'
    budgetRefreshDayCodex.value = 1
    budgetShowCountdownCodex.value = false
    budgetShowForecastCodex.value = false
    autoStartEnabled.value = false
    autoConnectivityTestEnabled.value = false
    switchNotifyEnabled.value = true
    roundRobinEnabled.value = false
    codexPreflightModelGuardEnabled.value = true
    codexSentinelEnabled.value = true
    codexSentinelTriggerCount.value = 2
    codexSentinelAutoQuarantine.value = true
    codexSentinelQuarantineMinutes.value = 60
    codexTraceEnabled.value = false
    notificationWebhookUrl.value = ''
    notificationWebhookMethod.value = 'POST'
    notificationWebhookHeaders.value = DEFAULT_NOTIFICATION_WEBHOOK_HEADERS
    notificationWebhookBody.value = DEFAULT_NOTIFICATION_WEBHOOK_BODY
    logRefreshIntervalSec.value = 30
    logFastRefreshIntervalSec.value = 3
  } finally {
    settingsLoading.value = false
  }
}

const persistAppSettings = async (): Promise<boolean> => {
  if (settingsLoading.value || saveBusy.value) return false
  saveBusy.value = true
  try {
    const normalizedBudgetTotal = Number.isFinite(budgetTotal.value) ? Math.max(0, budgetTotal.value) : 0
    budgetTotal.value = normalizedBudgetTotal
    const normalizedBudgetUsedAdjustment = Number.isFinite(budgetUsedAdjustment.value)
      ? budgetUsedAdjustment.value
      : 0
    budgetUsedAdjustment.value = normalizedBudgetUsedAdjustment
    const normalizedBudgetForecastMethod = normalizeBudgetForecastMethod(budgetForecastMethod.value)
    budgetForecastMethod.value = normalizedBudgetForecastMethod
    const normalizedBudgetTotalCodex = Number.isFinite(budgetTotalCodex.value)
      ? Math.max(0, budgetTotalCodex.value)
      : 0
    budgetTotalCodex.value = normalizedBudgetTotalCodex
    const normalizedBudgetUsedAdjustmentCodex = Number.isFinite(budgetUsedAdjustmentCodex.value)
      ? budgetUsedAdjustmentCodex.value
      : 0
    budgetUsedAdjustmentCodex.value = normalizedBudgetUsedAdjustmentCodex
    const normalizedBudgetForecastMethodCodex = normalizeBudgetForecastMethod(budgetForecastMethodCodex.value)
    budgetForecastMethodCodex.value = normalizedBudgetForecastMethodCodex
    const normalizedBudgetRefreshDay = Number.isFinite(budgetRefreshDay.value)
      ? Math.min(Math.max(Math.floor(budgetRefreshDay.value), 0), 6)
      : 1
    budgetRefreshDay.value = normalizedBudgetRefreshDay
    const normalizedBudgetCycleMode = budgetCycleMode.value === 'weekly' ? 'weekly' : 'daily'
    budgetCycleMode.value = normalizedBudgetCycleMode
    const normalizedBudgetRefreshDayCodex = Number.isFinite(budgetRefreshDayCodex.value)
      ? Math.min(Math.max(Math.floor(budgetRefreshDayCodex.value), 0), 6)
      : 1
    budgetRefreshDayCodex.value = normalizedBudgetRefreshDayCodex
    const normalizedBudgetCycleModeCodex = budgetCycleModeCodex.value === 'weekly' ? 'weekly' : 'daily'
    budgetCycleModeCodex.value = normalizedBudgetCycleModeCodex
    const normalizedNotificationWebhookMethod = normalizeNotificationWebhookMethod(notificationWebhookMethod.value)
    notificationWebhookMethod.value = normalizedNotificationWebhookMethod
    const triggerCount = Math.floor(codexSentinelTriggerCount.value)
    codexSentinelTriggerCount.value = Number.isFinite(triggerCount) && triggerCount > 0 ? Math.min(triggerCount, 5) : 2
    const minutes = Math.floor(codexSentinelQuarantineMinutes.value)
    codexSentinelQuarantineMinutes.value = Number.isFinite(minutes) && minutes > 0
      ? Math.min(Math.max(minutes, 5), 4320)
      : 60
    const normalizedLogRefreshIntervalSec = Number.isFinite(logRefreshIntervalSec.value)
      ? Math.min(Math.max(Math.floor(logRefreshIntervalSec.value), 1), 600)
      : 30
    logRefreshIntervalSec.value = normalizedLogRefreshIntervalSec
    const normalizedLogFastRefreshIntervalSec = Number.isFinite(logFastRefreshIntervalSec.value)
      ? Math.min(Math.max(Math.floor(logFastRefreshIntervalSec.value), 1), 60)
      : 3
    logFastRefreshIntervalSec.value = normalizedLogFastRefreshIntervalSec
    const payload: AppSettings = {
      show_heatmap: heatmapEnabled.value,
      show_home_title: homeTitleVisible.value,
      budget_total: normalizedBudgetTotal,
      budget_used_adjustment: normalizedBudgetUsedAdjustment,
      budget_forecast_method: normalizedBudgetForecastMethod,
      budget_cycle_enabled: budgetCycleEnabled.value,
      budget_cycle_mode: normalizedBudgetCycleMode,
      budget_refresh_time: budgetRefreshTime.value || '00:00',
      budget_refresh_day: normalizedBudgetRefreshDay,
      budget_show_countdown: budgetShowCountdown.value,
      budget_show_forecast: budgetShowForecast.value,
      budget_total_codex: normalizedBudgetTotalCodex,
      budget_used_adjustment_codex: normalizedBudgetUsedAdjustmentCodex,
      budget_forecast_method_codex: normalizedBudgetForecastMethodCodex,
      budget_cycle_enabled_codex: budgetCycleEnabledCodex.value,
      budget_cycle_mode_codex: normalizedBudgetCycleModeCodex,
      budget_refresh_time_codex: budgetRefreshTimeCodex.value || '00:00',
      budget_refresh_day_codex: normalizedBudgetRefreshDayCodex,
      budget_show_countdown_codex: budgetShowCountdownCodex.value,
      budget_show_forecast_codex: budgetShowForecastCodex.value,
      auto_start: autoStartEnabled.value,
      auto_connectivity_test: autoConnectivityTestEnabled.value,
      enable_switch_notify: switchNotifyEnabled.value,
      enable_round_robin: roundRobinEnabled.value,
      codex_preflight_model_guard_enabled: codexPreflightModelGuardEnabled.value,
      codex_sentinel_enabled: codexSentinelEnabled.value,
      codex_sentinel_trigger_count: codexSentinelTriggerCount.value,
      codex_sentinel_auto_quarantine: codexSentinelAutoQuarantine.value,
      codex_sentinel_quarantine_minutes: codexSentinelQuarantineMinutes.value,
      codex_trace_enabled: codexTraceEnabled.value,
      auto_update: autoUpdateEnabled.value,
      notification_webhook_url: notificationWebhookUrl.value.trim(),
      notification_webhook_method: normalizedNotificationWebhookMethod,
      notification_webhook_headers: notificationWebhookHeaders.value.trim(),
      notification_webhook_body: notificationWebhookBody.value.trim(),
      log_refresh_interval_sec: normalizedLogRefreshIntervalSec,
      log_fast_refresh_interval_sec: normalizedLogFastRefreshIntervalSec,
    }
    await saveAppSettings(payload)

    // 同步自动可用性监控设置到 HealthCheckService（复用旧字段名）
    await Call.ByName(
      'codeswitch/services.HealthCheckService.SetAutoAvailabilityPolling',
      autoConnectivityTestEnabled.value
    )

    // 更新缓存
    localStorage.setItem('app-settings-heatmap', String(heatmapEnabled.value))
    localStorage.setItem('app-settings-homeTitle', String(homeTitleVisible.value))
    localStorage.setItem('app-settings-budgetTotal', String(budgetTotal.value))
    localStorage.setItem('app-settings-budgetUsedAdjustment', String(budgetUsedAdjustment.value))
    localStorage.setItem('app-settings-budgetForecastMethod', budgetForecastMethod.value)
    localStorage.setItem('app-settings-budgetCycleEnabled', String(budgetCycleEnabled.value))
    localStorage.setItem('app-settings-budgetCycleMode', budgetCycleMode.value)
    localStorage.setItem('app-settings-budgetRefreshTime', budgetRefreshTime.value)
    localStorage.setItem('app-settings-budgetRefreshDay', String(budgetRefreshDay.value))
    localStorage.setItem('app-settings-budgetShowCountdown', String(budgetShowCountdown.value))
    localStorage.setItem('app-settings-budgetShowForecast', String(budgetShowForecast.value))
    localStorage.setItem('app-settings-budgetTotalCodex', String(budgetTotalCodex.value))
    localStorage.setItem('app-settings-budgetUsedAdjustmentCodex', String(budgetUsedAdjustmentCodex.value))
    localStorage.setItem('app-settings-budgetForecastMethodCodex', budgetForecastMethodCodex.value)
    localStorage.setItem('app-settings-budgetCycleEnabledCodex', String(budgetCycleEnabledCodex.value))
    localStorage.setItem('app-settings-budgetCycleModeCodex', budgetCycleModeCodex.value)
    localStorage.setItem('app-settings-budgetRefreshTimeCodex', budgetRefreshTimeCodex.value)
    localStorage.setItem('app-settings-budgetRefreshDayCodex', String(budgetRefreshDayCodex.value))
    localStorage.setItem('app-settings-budgetShowCountdownCodex', String(budgetShowCountdownCodex.value))
    localStorage.setItem('app-settings-budgetShowForecastCodex', String(budgetShowForecastCodex.value))
    localStorage.setItem('app-settings-autoStart', String(autoStartEnabled.value))
    localStorage.setItem('app-settings-autoConnectivityTest', String(autoConnectivityTestEnabled.value))
    localStorage.setItem('app-settings-switchNotify', String(switchNotifyEnabled.value))
    localStorage.setItem('app-settings-roundRobin', String(roundRobinEnabled.value))
    cacheCodexGuardSettings()
    localStorage.setItem('app-settings-codexTrace', String(codexTraceEnabled.value))
    localStorage.setItem('app-settings-autoUpdate', String(autoUpdateEnabled.value))
    localStorage.setItem('app-settings-notificationWebhookUrl', notificationWebhookUrl.value.trim())
    localStorage.setItem('app-settings-notificationWebhookMethod', normalizedNotificationWebhookMethod)
    localStorage.setItem('app-settings-notificationWebhookHeaders', notificationWebhookHeaders.value.trim())
    localStorage.setItem('app-settings-notificationWebhookBody', notificationWebhookBody.value.trim())
    localStorage.setItem('app-settings-logRefreshIntervalSec', String(logRefreshIntervalSec.value))
    localStorage.setItem('app-settings-logFastRefreshIntervalSec', String(logFastRefreshIntervalSec.value))

    window.dispatchEvent(new CustomEvent('app-settings-updated'))
    return true
  } catch (error) {
    console.error('failed to save app settings', error)
    return false
  } finally {
    saveBusy.value = false
  }
}

const sendTestNotificationWebhook = async () => {
  if (settingsLoading.value || saveBusy.value || testingWebhookNotification.value) return
  testingWebhookNotification.value = true
  try {
    const saved = await persistAppSettings()
    if (!saved) {
      alert(t('components.general.label.saveNotificationWebhookFailed'))
      return
    }
    await Call.ByName('codeswitch/services.NotificationService.TestWebhookNotification')
    alert(t('components.general.label.testNotificationWebhookSuccess'))
  } catch (error) {
    console.error('failed to send test notification webhook', error)
    alert(
      t('components.general.label.testNotificationWebhookFailed') +
        ': ' +
        extractErrorMessage(error, t('components.general.label.testNotificationWebhookFailed'))
    )
  } finally {
    testingWebhookNotification.value = false
  }
}

// 加载拉黑配置
const loadBlacklistSettings = async () => {
  blacklistLoading.value = true
  try {
    const settings = await getBlacklistSettings()
    blacklistThreshold.value = settings.failureThreshold
    blacklistDuration.value = settings.durationMinutes

    // 加载拉黑功能总开关
    const enabled = await getBlacklistEnabled()
    blacklistEnabled.value = enabled

    // 加载等级拉黑开关状态
    const levelEnabled = await getLevelBlacklistEnabled()
    levelBlacklistEnabled.value = levelEnabled
  } catch (error) {
    console.error('failed to load blacklist settings', error)
    // 使用默认值
    blacklistEnabled.value = false
    blacklistThreshold.value = 3
    blacklistDuration.value = 30
    levelBlacklistEnabled.value = false
  } finally {
    blacklistLoading.value = false
  }
}

// 保存拉黑配置
const saveBlacklistSettings = async () => {
  if (blacklistLoading.value || blacklistSaving.value) return
  blacklistSaving.value = true
  try {
    await updateBlacklistSettings(blacklistThreshold.value, blacklistDuration.value)
    alert('拉黑配置已保存')
  } catch (error) {
    console.error('failed to save blacklist settings', error)
    alert('保存失败：' + (error as Error).message)
  } finally {
    blacklistSaving.value = false
  }
}

// 切换拉黑功能总开关
const toggleBlacklist = async () => {
  if (blacklistLoading.value || blacklistSaving.value) return
  blacklistSaving.value = true
  try {
    await setBlacklistEnabled(blacklistEnabled.value)
  } catch (error) {
    console.error('failed to toggle blacklist', error)
    // 回滚状态
    blacklistEnabled.value = !blacklistEnabled.value
    alert('切换失败：' + (error as Error).message)
  } finally {
    blacklistSaving.value = false
  }
}

// 切换等级拉黑开关
const toggleLevelBlacklist = async () => {
  if (blacklistLoading.value || blacklistSaving.value) return
  blacklistSaving.value = true
  try {
    await setLevelBlacklistEnabled(levelBlacklistEnabled.value)
  } catch (error) {
    console.error('failed to toggle level blacklist', error)
    // 回滚状态
    levelBlacklistEnabled.value = !levelBlacklistEnabled.value
    alert('切换失败：' + (error as Error).message)
  } finally {
    blacklistSaving.value = false
  }
}

const handleExportBackup = async () => {
  if (backupExporting.value) return
  backupExporting.value = true
  try {
    await exportCodeSwitchBackup()
    showToast(zh.value ? '配置备份已导出' : 'Configuration exported', 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, zh.value ? '导出失败' : 'Export failed'), 'error')
  } finally {
    backupExporting.value = false
  }
}

const triggerBackupFileSelect = () => {
  backupFileInput.value?.click()
}

const onBackupFileChange = async (event: Event) => {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  try {
    const text = await file.text()
    const { bundle, summary } = parseCodeSwitchBackup(text)
    pendingBackupBundle.value = bundle
    pendingBackupSummary.value = summary
    pendingBackupFileName.value = file.name
  } catch (error) {
    pendingBackupBundle.value = null
    pendingBackupSummary.value = null
    pendingBackupFileName.value = ''
    showToast(extractErrorMessage(error, zh.value ? '备份文件解析失败' : 'Invalid backup file'), 'error')
  } finally {
    input.value = ''
  }
}

const clearPendingBackup = () => {
  pendingBackupBundle.value = null
  pendingBackupSummary.value = null
  pendingBackupFileName.value = ''
}

const handleConfirmImportBackup = async () => {
  if (!pendingBackupBundle.value || backupImporting.value) return
  if (
    backupMode.value === 'overwrite' &&
    !window.confirm(
      zh.value
        ? '覆盖还原将使用备份文件中的渠道列表替换当前同平台配置，确定继续吗？'
        : 'Overwrite existing provider lists with this backup?',
    )
  ) {
    return
  }
  backupImporting.value = true
  try {
    await importCodeSwitchBackup(pendingBackupBundle.value, backupMode.value)
    await Promise.all([loadAppSettings(), loadBlacklistSettings()])
    clearPendingBackup()
    showToast(zh.value ? '配置已成功导入并生效' : 'Configuration imported', 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, zh.value ? '导入失败' : 'Import failed'), 'error')
  } finally {
    backupImporting.value = false
  }
}

onMounted(async () => {
  await loadAppSettings()
  await loadBlacklistSettings()
})
</script>

<template>
  <div class="main-shell general-shell">
    <div class="general-page">
      <h1>{{ zh ? '系统设置' : 'System settings' }}</h1>
      <CollapsibleSection :title="zh ? '常规与外观' : 'General and appearance'" storage-key="appearance" :default-collapsed="false">
        <ListItem :label="label('heatmap')">
          <label class="mac-switch sm">
            <input :aria-label="label('heatmap')"
              type="checkbox"
              :disabled="settingsLoading || saveBusy"
              v-model="heatmapEnabled"
              @change="persistAppSettings"
            />
            <span></span>
          </label>
        </ListItem>
        <ListItem :label="label('language')">
          <LanguageSwitcher />
        </ListItem>
        <ListItem :label="label('theme')">
          <ThemeSetting />
        </ListItem>
      </CollapsibleSection>

      <CollapsibleSection :title="zh ? '调度与故障拉黑' : 'Routing and blacklisting'" storage-key="routing" :default-collapsed="false">
        <ListItem :label="label('roundRobin')" :tip="label('roundRobinHint')">
          <label class="mac-switch sm">
            <input :aria-label="label('roundRobin')"
              type="checkbox"
              :disabled="settingsLoading || saveBusy"
              v-model="roundRobinEnabled"
              @change="persistAppSettings"
            />
            <span></span>
          </label>
        </ListItem>
        <ListItem :label="label('enableBlacklist')" :tip="label('enableBlacklistHint')">
          <label class="mac-switch sm">
            <input :aria-label="label('enableBlacklist')"
              type="checkbox"
              :disabled="blacklistLoading || blacklistSaving"
              v-model="blacklistEnabled"
              @change="toggleBlacklist"
            />
            <span></span>
          </label>
        </ListItem>
        <ListItem :label="label('enableLevelBlacklist')" :tip="label('enableLevelBlacklistHint')">
          <label class="mac-switch sm">
            <input :aria-label="label('enableLevelBlacklist')"
              type="checkbox"
              :disabled="blacklistLoading || blacklistSaving"
              v-model="levelBlacklistEnabled"
              @change="toggleLevelBlacklist"
            />
            <span></span>
          </label>
        </ListItem>
        <ListItem :label="label('blacklistThreshold')">
          <select :aria-label="label('blacklistThreshold')"
            v-model.number="blacklistThreshold"
            :disabled="blacklistLoading || blacklistSaving"
            class="mac-select">
            <option v-for="n in 9" :key="n" :value="n">{{ n }} {{ label('times') }}</option>
          </select>
        </ListItem>
        <ListItem :label="label('blacklistDuration')">
          <select :aria-label="label('blacklistDuration')"
            v-model.number="blacklistDuration"
            :disabled="blacklistLoading || blacklistSaving"
            class="mac-select">
            <option v-for="n in [5, 15, 30, 60]" :key="n" :value="n">{{ n }} {{ label('minutes') }}</option>
          </select>
          <button class="btn btn-primary" :disabled="blacklistLoading || blacklistSaving" @click="saveBlacklistSettings">
            {{ label(blacklistSaving ? 'saving' : 'save') }}
          </button>
        </ListItem>
      </CollapsibleSection>

      <CollapsibleSection :title="t('components.general.title.codexDegradation')" storage-key="codexDegradation" :default-collapsed="false">
        <ListItem :label="label('codexPreflightModelGuardEnabled')" :tip="label('codexPreflightModelGuardEnabledHint')">
          <label class="mac-switch sm">
            <input :aria-label="label('codexPreflightModelGuardEnabled')"
              type="checkbox"
              :disabled="settingsLoading || saveBusy"
              v-model="codexPreflightModelGuardEnabled"
              @change="persistAppSettings"
            />
            <span></span>
          </label>
        </ListItem>
        <ListItem :label="label('codexSentinelEnabled')" :tip="label('codexSentinelEnabledHint')">
          <label class="mac-switch sm">
            <input :aria-label="label('codexSentinelEnabled')"
              type="checkbox"
              :disabled="settingsLoading || saveBusy"
              v-model="codexSentinelEnabled"
              @change="persistAppSettings"
            />
            <span></span>
          </label>
        </ListItem>
        <ListItem :label="label('codexSentinelTriggerCount')" :tip="label('codexSentinelTriggerCountHint')">
          <select :aria-label="label('codexSentinelTriggerCount')"
            class="mac-select"
            :disabled="settingsLoading || saveBusy || !codexSentinelEnabled"
            v-model.number="codexSentinelTriggerCount"
            @change="persistAppSettings"
          >
            <option v-for="n in 5" :key="n" :value="n">{{ n }}</option>
          </select>
        </ListItem>
        <ListItem :label="label('codexSentinelAutoQuarantine')" :tip="label('codexSentinelAutoQuarantineHint')">
          <label class="mac-switch sm">
            <input :aria-label="label('codexSentinelAutoQuarantine')"
              type="checkbox"
              :disabled="settingsLoading || saveBusy || !codexSentinelEnabled"
              v-model="codexSentinelAutoQuarantine"
              @change="persistAppSettings"
            />
            <span></span>
          </label>
        </ListItem>
        <ListItem :label="label('codexSentinelQuarantineMinutes')" :tip="label('codexSentinelQuarantineMinutesHint')">
          <input :aria-label="label('codexSentinelQuarantineMinutes')"
            type="number"
            class="base-input"
            min="5"
            max="4320"
            :disabled="settingsLoading || saveBusy || !codexSentinelEnabled || !codexSentinelAutoQuarantine"
            v-model.number="codexSentinelQuarantineMinutes"
            @change="persistAppSettings"
          />
        </ListItem>
      </CollapsibleSection>

      <CollapsibleSection :title="zh ? '异常通知与 Webhook' : 'Alerts and webhook'" storage-key="notifications">
        <ListItem :label="label('switchNotify')" :tip="label('switchNotifyHint')">
          <label class="mac-switch sm">
            <input :aria-label="label('switchNotify')"
              type="checkbox"
              :disabled="settingsLoading || saveBusy"
              v-model="switchNotifyEnabled"
              @change="persistAppSettings"
            />
            <span></span>
          </label>
        </ListItem>
        <template v-if="switchNotifyEnabled">
          <ListItem class="webhook" :label="label('notificationWebhookUrl')" :tip="t('components.general.hint.notificationWebhookUrl')">
            <select v-model="notificationWebhookMethod" class="mac-select" :aria-label="label('notificationWebhookMethod')" :disabled="settingsLoading || saveBusy">
              <option v-for="method in ['POST', 'PUT', 'PATCH', 'GET']" :key="method">{{ method }}</option>
            </select>
            <input v-model="notificationWebhookUrl" type="url" class="base-input" :aria-label="label('notificationWebhookUrl')"
              :placeholder="t('components.general.placeholder.notificationWebhookUrl')" :disabled="settingsLoading || saveBusy" />
            <button class="btn btn-outline" :disabled="settingsLoading || saveBusy || testingWebhookNotification" @click="sendTestNotificationWebhook">
              {{ testingWebhookNotification ? label('testingNotificationWebhook') : (zh ? '测试推送' : 'Send test') }}
            </button>
            <button class="btn btn-primary" :disabled="settingsLoading || saveBusy" @click="persistAppSettings">
              {{ label(saveBusy ? 'saving' : 'save') }}
            </button>
          </ListItem>
          <details>
            <summary>{{ zh ? '高级请求头与请求体模板' : 'Advanced headers and body template' }}</summary>
            <ListItem class="webhook" :label="label('notificationWebhookHeaders')" :tip="t('components.general.hint.notificationWebhookHeaders')">
              <textarea v-model="notificationWebhookHeaders" class="base-textarea" rows="3" spellcheck="false"
                :placeholder="notificationWebhookHeadersPlaceholder" :disabled="settingsLoading || saveBusy" />
            </ListItem>
            <ListItem class="webhook" :label="label('notificationWebhookBody')" :tip="t('components.general.hint.notificationWebhookBody')">
              <textarea v-model="notificationWebhookBody" class="base-textarea" rows="4" spellcheck="false"
                :placeholder="notificationWebhookBodyPlaceholder" :disabled="settingsLoading || saveBusy" />
            </ListItem>
          </details>
        </template>
      </CollapsibleSection>

      <CollapsibleSection :title="zh ? '监控、追踪与日志轮询' : 'Monitoring, tracing and log polling'" storage-key="monitoring">
        <ListItem :label="label('autoConnectivityTest')" :tip="label('autoConnectivityTestHint')">
          <label class="mac-switch sm">
            <input :aria-label="label('autoConnectivityTest')"
              type="checkbox"
              :disabled="settingsLoading || saveBusy"
              v-model="autoConnectivityTestEnabled"
              @change="persistAppSettings"
            />
            <span></span>
          </label>
        </ListItem>
        <ListItem :label="label('codexTrace')" :tip="label('codexTraceHint')">
          <label class="mac-switch sm">
            <input :aria-label="label('codexTrace')"
              type="checkbox"
              :disabled="settingsLoading || saveBusy"
              v-model="codexTraceEnabled"
              @change="persistAppSettings"
            />
            <span></span>
          </label>
        </ListItem>
        <ListItem :label="label('logsRefreshInterval')" :tip="label('logsRefreshIntervalHint')">
          <input :aria-label="label('logsRefreshInterval')"
            type="number"
            class="base-input"
            min="1"
            max="600"
            :disabled="settingsLoading || saveBusy"
            v-model.number="logRefreshIntervalSec"
            @change="persistAppSettings"
          />
        </ListItem>
        <ListItem :label="label('logsFastRefreshInterval')" :tip="label('logsFastRefreshIntervalHint')">
          <input :aria-label="label('logsFastRefreshInterval')"
            type="number"
            class="base-input"
            min="1"
            max="60"
            :disabled="settingsLoading || saveBusy"
            v-model.number="logFastRefreshIntervalSec"
            @change="persistAppSettings"
          />
        </ListItem>
      </CollapsibleSection>

      <SecuritySettings />

      <CollapsibleSection
        :title="zh ? '配置备份与导入导出' : 'Configuration Backup & Restore'"
        storage-key="configBackup"
        :default-collapsed="false"
      >
        <ListItem
          :label="zh ? '导出当前全量配置' : 'Export Configuration'"
          :tip="zh ? '导出所有平台供应商、系统设置、拉黑策略与自定义模型价格为 JSON 备份文件' : 'Export providers, system settings, blacklist rules, and custom prices as JSON'"
        >
          <button type="button" class="btn btn-outline" :disabled="backupExporting" @click="handleExportBackup">
            {{ backupExporting ? (zh ? '导出中...' : 'Exporting...') : (zh ? '导出配置 JSON' : 'Export JSON') }}
          </button>
        </ListItem>

        <ListItem
          :label="zh ? '从备份文件导入' : 'Import from Backup'"
          :tip="zh ? '合并导入会按渠道名更新或新增并保留现有其他渠道；覆盖还原会完整替换为备份中的渠道列表' : 'Merge updates/appends providers by name; Overwrite replaces provider lists with backup'"
        >
          <input
            ref="backupFileInput"
            type="file"
            accept="application/json,.json"
            class="sr-only"
            @change="onBackupFileChange"
          />
          <select v-model="backupMode" class="mac-select backup-mode-select">
            <option value="merge">{{ zh ? '合并导入（推荐）' : 'Merge (Recommended)' }}</option>
            <option value="overwrite">{{ zh ? '覆盖还原' : 'Overwrite' }}</option>
          </select>
          <button type="button" class="btn btn-outline" :disabled="backupImporting" @click="triggerBackupFileSelect">
            {{ zh ? '选择备份文件' : 'Select JSON' }}
          </button>
        </ListItem>

        <div v-if="pendingBackupSummary" class="backup-preview-bar">
          <div class="backup-preview-meta">
            <strong>{{ pendingBackupFileName }}</strong>
            <span>
              Claude {{ pendingBackupSummary.claudeCount }} ·
              Codex {{ pendingBackupSummary.codexCount }} ·
              Gemini {{ pendingBackupSummary.geminiCount }} ·
              Image {{ pendingBackupSummary.gptImageCount }}
              <template v-if="pendingBackupSummary.customPriceCount > 0">
                · {{ zh ? '自定义定价' : 'Prices' }} {{ pendingBackupSummary.customPriceCount }}
              </template>
            </span>
          </div>
          <div class="backup-preview-actions">
            <button type="button" class="btn btn-outline" :disabled="backupImporting" @click="clearPendingBackup">
              {{ t('common.cancel') }}
            </button>
            <button type="button" class="btn btn-primary" :disabled="backupImporting" @click="handleConfirmImportBackup">
              {{ backupImporting ? (zh ? '导入中...' : 'Importing...') : (zh ? '确认导入' : 'Confirm Import') }}
            </button>
          </div>
        </div>
      </CollapsibleSection>
    </div>
  </div>
</template>

<style scoped>
h1 { margin: 0; color: var(--mac-text); font-size: 18px; font-weight: 600; }
.general-page :deep(.mac-list-row) { box-sizing: border-box; padding-block: 6px; }
input[type="number"] { width: 112px; }
.webhook :deep(.mac-list-control) { flex: 1; min-width: 0; }
.webhook .mac-select { min-width: 88px; }
.webhook input { flex: 1; min-width: 0; }
.webhook textarea { font-family: var(--font-mono); }
details { border-top: 1px solid var(--mac-divider); }
summary { cursor: pointer; padding: 10px 14px; font-size: 13px; }
.backup-mode-select { min-width: 146px; }
.backup-preview-bar {
  border-top: 1px solid var(--mac-divider);
  padding: 10px 14px;
  background: var(--mac-surface-strong);
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
  font-size: 12px;
}
.backup-preview-meta {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.backup-preview-meta strong {
  color: var(--mac-text);
  font-family: var(--font-mono);
  word-break: break-all;
}
.backup-preview-meta span {
  color: var(--mac-text-secondary);
}
.backup-preview-actions {
  display: inline-flex;
  gap: 8px;
}
@media (max-width: 720px) {
  .webhook { flex-direction: column; align-items: stretch; gap: 6px; }
  .webhook :deep(.mac-list-control) { flex-wrap: wrap; width: 100%; justify-content: flex-start; }
  .webhook input { flex: 1 1 100%; width: 100%; }
  .general-page :deep(.mac-list-row) { flex-wrap: wrap; gap: 8px; }
  .general-page :deep(.mac-list-control) { flex-shrink: 1; min-width: 0; flex-wrap: wrap; }
}
</style>
