<script setup lang="ts">
import { ref, onMounted, onUnmounted, onActivated, onDeactivated, computed } from 'vue'
import BaseModal from '../common/BaseModal.vue'
import BaseButton from '../common/BaseButton.vue'
import InfoTip from '../common/InfoTip.vue'
import { useI18n } from 'vue-i18n'
import {
  getLatestResults,
  runAllChecks,
  runSingleCheck,
  setAvailabilityMonitorEnabled,
  isPollingRunning,
  saveAvailabilityConfig,
  setPollIntervalSeconds,
  getPollIntervalSeconds,
  getNextPollIn,
  ProviderTimeline,
  HealthStatus,
} from '../../services/healthcheck'

const { t, locale } = useI18n()
const zh = computed(() => locale.value.startsWith('zh'))

// 状态
const loading = ref(true)
const refreshing = ref(false)
const timelines = ref<Record<string, ProviderTimeline[]>>({})
const pollingRunning = ref(false)
const lastUpdated = ref<Date | null>(null)
const nextRefreshIn = ref(0)

// 检测间隔设置
const pollIntervalInput = ref(60) // 用户输入（秒）
const pollIntervalCurrent = ref(60) // 后端实际生效值（秒）
const savingInterval = ref(false)
const MIN_POLL_INTERVAL = 30
const MAX_POLL_INTERVAL = 3600

// 配置编辑弹窗状态
const showConfigModal = ref(false)
const savingConfig = ref(false)
const activeProvider = ref<(ProviderTimeline & { platform: string }) | null>(null)
const configForm = ref({
  testModel: '',
  testEndpoint: '',
  timeout: 15000,
  maxTokens: 0,
  stream: false,
})

let countdownTimer: ReturnType<typeof setInterval> | null = null
let timerVersion = 0
let pageActive = false

const statusLabels = computed(() => ({
  operational: t('availability.stats.operational'),
  degraded: t('availability.stats.degraded'),
  failed: t('availability.stats.failed'),
  pending: zh.value ? '等待首次检测' : 'Awaiting first check',
  disabled: t('availability.notMonitored'),
}))

function resultStatus(status: string) {
  if (status === HealthStatus.OPERATIONAL || status === HealthStatus.DEGRADED) return status
  return 'failed'
}

function monitorStatus(timeline: ProviderTimeline) {
  if (!timeline.availabilityMonitorEnabled) return 'disabled'
  return timeline.latest ? resultStatus(timeline.latest.status) : 'pending'
}

const statusStats = computed(() => {
  const stats = { operational: 0, degraded: 0, failed: 0, pending: 0, disabled: 0 }
  for (const group of Object.values(timelines.value)) {
    for (const timeline of group || []) stats[monitorStatus(timeline)]++
  }
  return stats
})

// 计算属性：所有平台列表（过滤掉空平台）
const platforms = computed(() =>
  Object.keys(timelines.value).filter((platform) => (timelines.value[platform]?.length || 0) > 0)
)

// 平台分组折叠状态：记录被折叠的平台
const collapsedPlatforms = ref<Set<string>>(new Set())
const togglePlatform = (platform: string) => {
  const next = new Set(collapsedPlatforms.value)
  if (next.has(platform)) {
    next.delete(platform)
  } else {
    next.add(platform)
  }
  collapsedPlatforms.value = next
}
const isPlatformCollapsed = (platform: string) => collapsedPlatforms.value.has(platform)

// 加载数据
async function loadData() {
  try {
    timelines.value = await getLatestResults()
    pollingRunning.value = await isPollingRunning()
    lastUpdated.value = new Date()
  } catch (error) {
    console.error('Failed to load availability data:', error)
  } finally {
    loading.value = false
  }
}

// 刷新全部
async function refreshAll() {
  if (refreshing.value) return
  refreshing.value = true
  try {
    await runAllChecks()
    await loadData()
  } catch (error) {
    console.error('Failed to refresh:', error)
  } finally {
    refreshing.value = false
  }
}

// 检测单个 Provider
async function checkSingle(platform: string, providerId: number) {
  try {
    await runSingleCheck(platform, providerId)
    await loadData()
  } catch (error) {
    console.error('Failed to check provider:', error)
  }
}

// 切换监控开关
async function toggleMonitor(platform: string, providerId: number, enabled: boolean) {
  try {
    await setAvailabilityMonitorEnabled(platform, providerId, enabled)
    await loadData() // 刷新当前页面

    // 通知主页面刷新供应商列表
    window.dispatchEvent(new CustomEvent('providers-updated', {
      detail: { platform, providerId, enabled }
    }))
  } catch (error) {
    console.error('Failed to toggle monitor:', error)
  }
}

// 启用监控并打开配置编辑
async function enableMonitoringAndEdit(platform: string, timeline: ProviderTimeline) {
  try {
    await toggleMonitor(platform, timeline.providerId, true)
    // 等待状态更新后打开配置弹窗
    editConfig(platform, { ...timeline, availabilityMonitorEnabled: true })
  } catch (error) {
    console.error('Failed to enable monitoring and edit:', error)
  }
}

// 格式化时间
function formatTime(dateStr: string): string {
  if (!dateStr) return '-'
  const date = new Date(dateStr)
  return date.toLocaleTimeString(locale.value, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

// 格式化上次更新时间
function formatLastUpdated(): string {
  if (!lastUpdated.value) return '-'
  return lastUpdated.value.toLocaleTimeString(locale.value, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

async function startRefreshTimer() {
  stopRefreshTimer()
  if (!pageActive) return
  const version = timerVersion
  const syncCountdown = async () => {
    let remaining = 0
    try {
      remaining = await getNextPollIn()
    } catch (error) {
      console.warn('Failed to sync poll countdown', error)
    }
    if (version === timerVersion) {
      nextRefreshIn.value = remaining > 0 ? remaining : pollIntervalCurrent.value
    }
  }

  await syncCountdown()
  // The page may have been deactivated or the interval changed during the RPC.
  if (version !== timerVersion) return
  let syncing = false
  countdownTimer = setInterval(async () => {
    if (syncing || --nextRefreshIn.value > 0) return
    syncing = true
    await loadData()
    if (version === timerVersion) await syncCountdown()
    syncing = false
  }, 1000)
}

function stopRefreshTimer() {
  timerVersion++
  if (countdownTimer !== null) clearInterval(countdownTimer)
  countdownTimer = null
}

// 打开配置编辑弹窗
function editConfig(platform: string, timeline: ProviderTimeline) {
  activeProvider.value = { ...timeline, platform }
  const cfg = timeline.availabilityConfig || {}
  configForm.value = {
    testModel: cfg.testModel || '',
    testEndpoint: cfg.testEndpoint || '',
    timeout: cfg.timeout || 15000,
    maxTokens: cfg.maxTokens || 0,
    stream: !!cfg.stream,
  }
  showConfigModal.value = true
}

// 关闭配置编辑弹窗
function closeConfigModal() {
  showConfigModal.value = false
  activeProvider.value = null
}

// 保存配置
async function saveConfig() {
  if (!activeProvider.value) return
  savingConfig.value = true
  try {
    await saveAvailabilityConfig(activeProvider.value.platform, activeProvider.value.providerId, {
      testModel: configForm.value.testModel,
      testEndpoint: configForm.value.testEndpoint,
      timeout: Number(configForm.value.timeout) || 15000,
      maxTokens: Number(configForm.value.maxTokens) || 0,
      stream: !!configForm.value.stream,
    })
    showConfigModal.value = false
    await loadData()
    // 通知主页面重新加载供应商，避免其持有的旧配置在下次保存时覆盖本次修改
    window.dispatchEvent(new CustomEvent('providers-updated', {
      detail: { platform: activeProvider.value?.platform, providerId: activeProvider.value?.providerId },
    }))
  } catch (error) {
    console.error('Failed to save availability config:', error)
  } finally {
    savingConfig.value = false
  }
}

// 保存检测间隔
async function savePollInterval() {
  const seconds = Number(pollIntervalInput.value) || 60
  if (seconds < MIN_POLL_INTERVAL || seconds > MAX_POLL_INTERVAL) {
    return
  }
  savingInterval.value = true
  try {
    await setPollIntervalSeconds(seconds)
    await loadPollInterval()
    await loadData()
    // 间隔已变，重启前端刷新定时器
    void startRefreshTimer()
  } catch (error) {
    console.error('Failed to save poll interval:', error)
  } finally {
    savingInterval.value = false
  }
}

// 读取后端实际生效的检测间隔
async function loadPollInterval() {
  try {
    const seconds = await getPollIntervalSeconds()
    pollIntervalCurrent.value = seconds || 60
    pollIntervalInput.value = seconds || 60
  } catch (error) {
    console.error('Failed to load poll interval:', error)
  }
}

// 显示配置值（为空时标注默认）
function displayConfigValue(value: string | number | undefined, label: string) {
  if (value === undefined || value === null || value === '' || value === 0) {
    return `${label}（${t('availability.default')}）`
  }
  return String(value)
}

const handleProvidersUpdated = () => {
  void loadData()
}

function activatePage() {
  if (pageActive) return
  pageActive = true
  window.addEventListener('providers-updated', handleProvidersUpdated)
  void loadData()
  void loadPollInterval().then(startRefreshTimer)
}

function deactivatePage() {
  pageActive = false
  window.removeEventListener('providers-updated', handleProvidersUpdated)
  stopRefreshTimer()
}

onMounted(activatePage)
onActivated(activatePage)
onDeactivated(deactivatePage)
onUnmounted(deactivatePage)

function configSummary({ availabilityConfig: cfg }: ProviderTimeline) {
  return [
    t('availability.currentModel') + ' · ' + displayConfigValue(cfg?.testModel, t('availability.defaultModel')),
    t('availability.currentEndpoint') + ' · ' + displayConfigValue(cfg?.testEndpoint, t('availability.defaultEndpoint')),
    t('availability.currentTimeout') + ' · ' + (cfg?.timeout || 15000) + ' ms',
  ].join('\n')
}
</script>

<template>
  <div class="availability-page">
    <header>
      <h1>{{ t('availability.title') }}</h1>
      <div class="stats">
        <span v-for="(count, status) in statusStats" :key="status" :class="status">
          {{ statusLabels[status] }} <strong>{{ count }}</strong>
        </span>
      </div>
      <BaseButton :disabled="refreshing" @click="refreshAll">{{ t(refreshing ? 'availability.refreshing' : 'availability.refreshAll') }}</BaseButton>
    </header>
    <form class="poll-controls mac-panel" @submit.prevent="savePollInterval">
      <label for="interval">{{ t('availability.settings.pollInterval') }}</label>
      <InfoTip :text="t('availability.settings.pollIntervalHint')" />
      <input id="interval" v-model.number="pollIntervalInput" type="number" class="base-input" required
        :min="MIN_POLL_INTERVAL" :max="MAX_POLL_INTERVAL" />
      {{ t('availability.settings.seconds') }}
      <BaseButton variant="outline" type="submit"
        :disabled="savingInterval || pollIntervalInput < MIN_POLL_INTERVAL || pollIntervalInput > MAX_POLL_INTERVAL">
        {{ t(savingInterval ? 'common.saving' : 'common.save') }}
      </BaseButton>
      <span class="updated">{{ t('availability.lastUpdate') }} {{ formatLastUpdated() }}</span>
      <span v-if="pollingRunning">{{ t('availability.nextRefresh') }} {{ nextRefreshIn }}s</span>
      <span v-else class="degraded">{{ t('availability.autoMonitorOff') }}</span>
    </form>

    <p v-if="loading">{{ t('components.logs.loading') }}</p>
    <p v-else-if="!platforms.length">{{ t('availability.noProviders') }}</p>
    <div v-else class="mac-panel table-wrap">
      <table>
        <thead>
          <tr>
            <th>{{ t('availability.providers') }}</th>
            <th>{{ t('components.logs.filters.platform') }}</th>
            <th>{{ zh ? '状态' : 'Status' }}</th>
            <th>{{ zh ? '延迟' : 'Latency' }}</th>
            <th>{{ zh ? '可用率' : 'Uptime' }}</th>
            <th>{{ zh ? '最近 20 次' : 'Last 20 checks' }}</th>
            <th>{{ zh ? '操作' : 'Actions' }}</th>
          </tr>
        </thead>
        <tbody v-for="platform in platforms" :key="platform">
          <tr class="group">
            <th colspan="7">
              <button :aria-expanded="!isPlatformCollapsed(platform)" @click="togglePlatform(platform)">
                {{ isPlatformCollapsed(platform) ? '▸' : '▾' }} {{ platform }} · {{ timelines[platform].length }}
              </button>
            </th>
          </tr>
          <tr v-for="timeline in timelines[platform]" v-show="!isPlatformCollapsed(platform)" :key="timeline.providerId">
            <td>
              <div class="channel">
                <label class="mac-switch sm">
                  <input type="checkbox" :checked="timeline.availabilityMonitorEnabled"
                    :aria-label="t('availability.enableMonitoring') + ' ' + timeline.providerName"
                    @change="toggleMonitor(platform, timeline.providerId, !timeline.availabilityMonitorEnabled)" />
                  <span></span>
                </label>
                <span class="name" :title="timeline.providerName">{{ timeline.providerName }}</span>
                <InfoTip :text="configSummary(timeline)" />
              </div>
            </td>
            <td>{{ platform }}</td>
            <td>
              <div class="status" :class="monitorStatus(timeline)">
                {{ statusLabels[monitorStatus(timeline)] }}
                <InfoTip v-if="timeline.availabilityMonitorEnabled && timeline.latest?.errorMessage" :text="timeline.latest.errorMessage" />
              </div>
            </td>
            <td>{{ timeline.latest?.latencyMs != null ? timeline.latest.latencyMs + ' ms' : '—' }}</td>
            <td>
              <strong v-if="timeline.latest || timeline.items?.length" :class="{ failed: timeline.uptime === 0 }">
                {{ timeline.uptime.toFixed(1) }}%
              </strong>
              <span v-else>—</span>
            </td>
            <td>
              <div v-if="timeline.items?.length" class="history">
                <span v-for="item in timeline.items.slice(0, 20)" :key="item.id"
                  :class="resultStatus(item.status)"
                  :title="[formatTime(item.checkedAt), statusLabels[resultStatus(item.status)], item.latencyMs + ' ms', item.errorMessage].filter(Boolean).join(' · ')" />
              </div>
              <span v-else>—</span>
            </td>
            <td>
              <template v-if="timeline.availabilityMonitorEnabled">
                <button class="action" @click="checkSingle(platform, timeline.providerId)">{{ t('availability.check') }}</button>
                <button class="action" @click="editConfig(platform, timeline)">{{ zh ? '配置' : 'Configure' }}</button>
              </template>
              <button v-else class="action" @click="enableMonitoringAndEdit(platform, timeline)">{{ t('availability.enableMonitoring') }}</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <BaseModal :open="showConfigModal" :title="t('availability.configTitle') + ' · ' + activeProvider?.providerName" @close="closeConfigModal">
      <form id="availability-config" class="config" @submit.prevent="saveConfig">
        <label v-for="field in (['testModel', 'testEndpoint'] as const)" :key="field" class="form-field">
          <span>{{ t('availability.field.' + field) }}</span>
          <input v-model="configForm[field]" :placeholder="t('availability.placeholder.' + field)" />
        </label>
        <div v-for="field in (['timeout', 'maxTokens'] as const)" :key="field" class="form-field">
          <span><label :for="'availability-' + field">{{ t('availability.field.' + field) }}</label> <InfoTip :text="t('availability.hint.' + field)" /></span>
          <input :id="'availability-' + field" v-model.number="configForm[field]" type="number" :min="field === 'timeout' ? 1000 : 0"
            :placeholder="t('availability.placeholder.' + field)" />
        </div>
        <div class="channel">
          {{ t('availability.field.stream') }} <InfoTip :text="t('availability.hint.stream')" />
          <label class="mac-switch sm">
            <input v-model="configForm.stream" type="checkbox" :aria-label="t('availability.field.stream')" />
            <span></span>
          </label>
        </div>
      </form>
      <template #footer>
        <BaseButton variant="outline" @click="closeConfigModal">{{ t('common.cancel') }}</BaseButton>
        <BaseButton form="availability-config" type="submit" :disabled="savingConfig">
          {{ t(savingConfig ? 'common.saving' : 'common.save') }}
        </BaseButton>
      </template>
    </BaseModal>
  </div>
</template>

<style scoped>
.availability-page {
  width: 100%;
  max-width: var(--page-max-width);
  padding: var(--page-padding-y) var(--page-padding-x);
  margin: auto;
  box-sizing: border-box;
  color: var(--mac-text);
  font-size: 13px;
  font-variant-numeric: tabular-nums;
}
header, .stats, .poll-controls, .channel, .status, .history { display: flex; gap: 8px; align-items: center; }
header, .stats, .poll-controls { flex-wrap: wrap; }
header { justify-content: space-between; gap: 12px; }
h1 { font-size: 18px; font-weight: 600; margin: 0; }
.stats { flex: 1; gap: 6px 16px; }
.stats span { white-space: nowrap; }
.poll-controls { padding: 6px 12px; margin: 10px 0; color: var(--mac-text-secondary); font-size: 12px; }
.poll-controls input { width: 80px; }
.updated { margin-left: auto; }
.table-wrap { overflow-x: auto; }
table { width: 100%; border-collapse: collapse; font-size: 12.5px; white-space: nowrap; }
th, td { padding: 4px 10px; text-align: left; border-bottom: 1px solid var(--mac-divider); }
th { font-weight: 500; color: var(--mac-text-secondary); }
thead th { height: 34px; }
.group th { padding: 0; background: var(--mac-surface-strong); }
button.action, .group button { padding: 5px 8px; background: none; color: var(--mac-accent); border: 0; cursor: pointer; font-size: 12px; }
.group button { width: 100%; text-align: left; color: var(--mac-text); font-weight: 600; text-transform: capitalize; }
.action:hover, tbody tr:hover { background: var(--mac-divider); }
.name { max-width: 200px; overflow: hidden; text-overflow: ellipsis; font-weight: 500; }
.status::before { content: ''; width: 7px; height: 7px; border-radius: 50%; background: currentColor; }
.history { gap: 2px; }
.history span { width: 5px; height: 15px; border-radius: 2px; background: currentColor; }
.operational { color: #078453; }
.degraded { color: #a16207; }
.failed { color: #dc2626; }
.disabled { color: var(--mac-text-secondary); }
.pending { color: var(--mac-accent); }
html.dark .operational { color: #34d399; }
html.dark .degraded { color: #fbbf24; }
html.dark .failed { color: #f87171; }
.config { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(245px, 100%), 1fr)); gap: 12px; font-size: 13px; }
.config input { min-width: 0; }
@media (max-width: 760px) {
  .updated { margin-left: 0; }
  .stats { order: 1; flex-basis: 100%; }
}
</style>
