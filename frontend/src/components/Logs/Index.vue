<template>
  <div class="logs-page">
    <div class="logs-header">
      <h1>{{ t('components.logs.title') }}</h1>
      <div class="refresh-indicator">
        <BaseButton variant="outline" :aria-expanded="trendOpen" @click="trendOpen = !trendOpen">
          {{ trendOpen ? '▾' : '▸' }} {{ zh ? '用量趋势' : 'Usage trend' }}
        </BaseButton>
        <BaseButton variant="outline" @click="openMaintenance">{{ t('components.logs.maintenance.title') }}</BaseButton>
        <span>{{ t('components.logs.nextRefresh', { seconds: countdown }) }}</span>
        <BaseButton :disabled="loading" @click="manualRefresh">{{ t('components.logs.refresh') }}</BaseButton>
      </div>
    </div>

    <section class="metrics">
      <span>{{ zh ? '今日请求' : 'Requests today' }} <strong>{{ stats ? formatNumber(stats.total_requests) : '—' }}</strong></span>
      <span>{{ zh ? '成功率' : 'Success rate' }} <strong>{{ successRate }}</strong></span>
      <button type="button" :title="t('components.logs.summary.tokenScope')" @click="openTokenDetailModal">
        Tokens · {{ t('components.logs.tokenLabels.input') }} <strong>{{ stats ? formatTokenNumber(stats.input_tokens) : '—' }}</strong>
        {{ t('components.logs.tokenLabels.output') }} <strong>{{ stats ? formatTokenNumber(stats.output_tokens) : '—' }}</strong>
        {{ t('components.logs.summary.cache') }} <strong>{{ stats ? formatTokenNumber(stats.cache_read_tokens) : '—' }}</strong>
        {{ stats ? formatCacheHitRate(stats.cache_read_tokens, stats.input_tokens) : '' }}
      </button>
      <button type="button" :title="t('components.logs.summary.costScope')" @click="openCostDetailModal">
        {{ zh ? '今日预估费用' : 'Est. cost today' }}
        <strong>{{ stats ? formatEstimatedCost(stats.cost_total, stats.total_requests, stats.unpriced_requests) : '—' }}</strong>
        <small
          v-if="stats && stats.official_cost_total !== undefined && Math.abs(stats.official_cost_total - stats.cost_total) >= 0.005"
          class="metadata-secondary"
        >
          ({{ zh ? '官方折算' : 'Official' }} {{ formatCurrency(stats.official_cost_total) }})
        </small>
        <small v-if="stats?.unpriced_requests">{{ t('components.logs.summary.unpriced', { count: stats.unpriced_requests }) }}</small>
      </button>
      <InfoTip :text="t('components.logs.summary.scope')" />
    </section>
    <section v-if="trendOpen" class="logs-chart">
      <Line :data="chartData" :options="chartOptions" />
    </section>

    <BaseModal :open="maintenanceOpen" :title="t('components.logs.maintenance.title')" @close="maintenanceOpen = false">
      <div class="maintenance-header">
        <p>{{ t('components.logs.maintenance.subtitle') }}</p>
        <div class="maintenance-actions">
          <BaseButton variant="outline" size="sm" :disabled="maintenanceLoading" @click="loadMaintenanceInfo">
            {{ t('components.logs.maintenance.refresh') }}
          </BaseButton>
          <BaseButton
            variant="danger"
            size="sm"
            :disabled="maintenanceLoading || cleanupBusy || !maintenanceInfo || maintenanceInfo.expired_rows <= 0"
            @click="cleanupExpiredLogs"
          >
            {{ cleanupBusy ? t('components.logs.maintenance.cleaning') : t('components.logs.maintenance.cleanup') }}
          </BaseButton>
        </div>
      </div>

      <div class="maintenance-body">
        <label class="retention-control">
          <span>{{ t('components.logs.maintenance.retentionDays') }}</span>
          <input
            v-model.number="retentionDaysInput"
            class="base-input retention-input"
            min="0"
            max="3650"
            type="number"
          />
          <BaseButton size="sm" :disabled="maintenanceLoading || saveRetentionBusy" @click="saveRetentionDays">
            {{ saveRetentionBusy ? t('components.logs.maintenance.saving') : t('components.logs.maintenance.save') }}
          </BaseButton>
        </label>

        <div class="maintenance-grid">
          <div v-for="item in maintenanceStats" :key="item.label" class="maintenance-stat">
            <span>{{ item.label }}</span>
            <strong>{{ item.value }}</strong>
          </div>
        </div>

        <p v-if="maintenanceInfo?.manual_vacuum_recommended" class="maintenance-warning">
          {{ t('components.logs.maintenance.vacuumHint') }}
        </p>
        <p v-if="maintenanceMessage" class="maintenance-message">{{ maintenanceMessage }}</p>
      </div>
    </BaseModal>

    <form class="logs-filter-row" @submit.prevent="applyFilters">
      <div class="filter-fields">
        <label class="filter-field">
          <span>{{ t('components.logs.filters.platform') }}</span>
          <select v-model="filters.platform" @change="changePlatform" class="mac-select">
            <option value="">{{ t('components.logs.filters.allPlatforms') }}</option>
            <option value="claude">Claude</option>
            <option value="codex">Codex</option>
            <option value="gemini">Gemini</option>
            <option value="gpt-image">{{ zh ? 'GPT 生图' : 'GPT Image' }}</option>
          </select>
        </label>
        <label class="filter-field">
          <span>{{ t('components.logs.filters.provider') }}</span>
          <select v-model="filters.provider" class="mac-select">
            <option value="">{{ t('components.logs.filters.allProviders') }}</option>
            <option v-if="filters.provider && !providerOptions.includes(filters.provider)" :value="filters.provider">{{ filters.provider }}</option>
            <option v-for="provider in providerOptions" :key="provider" :value="provider">
              {{ provider }}
            </option>
          </select>
        </label>
      </div>
      <div class="filter-actions">
        <BaseButton type="submit" :disabled="loading">
          {{ t('components.logs.query') }}
        </BaseButton>
      </div>
    </form>

    <section class="logs-table-wrapper">
      <table class="logs-table">
        <thead>
          <tr>
            <th class="col-time">{{ t('components.logs.table.time') }}</th>
            <th class="col-provider">{{ t('components.logs.table.providerPlatform') }}</th>
            <th class="col-model">{{ t('components.logs.table.model') }}</th>
            <th class="col-http">{{ t('components.logs.table.httpCode') }}</th>
            <th class="col-timing">{{ t('components.logs.table.timing') }}</th>
            <th class="col-tokens">{{ t('components.logs.table.tokens') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="item in pagedLogs"
            :key="item.id"
            :class="[{ 'processing-row': isProcessingLog(item) }, 'log-detail-row']"
            :title="t('components.logs.detail.hint')"
            @click="openDetailModal(item)"
          >
            <td class="time-cell" :title="formatTime(item.created_at)">{{ formatShortTime(item.created_at) }}</td>
            <td class="stacked-cell">
              <div class="cell-primary">{{ item.provider || '—' }}</div>
              <small class="cell-secondary">{{ item.platform || '—' }}</small>
            </td>
            <td class="stacked-cell model-cell" :title="modelTooltip(item)">
              <span :class="{ mismatch: modelComparison(item) === 'different' }">
                {{ item.requested_model || item.model || '—' }}
                <template v-if="modelComparison(item) === 'different'"> → {{ item.response_model }}</template>
              </span>
              <strong v-if="item.is_degraded" class="degraded">{{ zh ? '降智' : 'Degraded' }}</strong>
            </td>
            <td :class="['code', 'stacked-cell', httpCodeClassForLog(item)]">
              <div class="cell-primary">
                <span v-if="isProcessingLog(item)" class="processing-tag">{{ t('components.logs.status.processing') }}</span>
                <span v-else>{{ item.http_code || '—' }}</span>
                <span v-if="item.error_message" class="error-flag" :title="t('components.logs.detail.hasError')">⚠</span>
              </div>
              <span :class="['stream-tag', 'compact', item.is_stream ? 'on' : 'off']">{{ formatStream(item.is_stream) }}</span>
            </td>
            <td class="timing-cell">
              <span
                :class="['duration-tag', durationColorForLog(item, item.first_token_duration_sec)]"
                :title="t('components.logs.table.firstToken')"
              >{{ formatFirstTokenDuration(item) }}</span>
              <span class="timing-split">/</span>
              <span
                :class="['duration-tag', durationColor(item.duration_sec)]"
                :title="t('components.logs.table.duration')"
              >{{ formatDuration(item.duration_sec) }}</span>
            </td>
            <td class="token-cell" :title="tokenTooltip(item)">
              <div>
                <span class="token-label">{{ t('components.logs.tokenLabels.input') }}</span>
                <span class="token-value">{{ formatLogTokenNumber(item, item.input_tokens) }}</span>
                <span class="token-split">·</span>
                <span class="token-label">{{ t('components.logs.tokenLabels.output') }}</span>
                <span class="token-value">{{ formatLogTokenNumber(item, item.output_tokens) }}</span>
              </div>
              <div v-if="tokenExtras(item).length" class="token-extras">
                <span v-for="extra in tokenExtras(item)" :key="extra.key" class="token-extra">
                  <span class="token-label">{{ extra.label }}</span>
                  <span class="token-value">{{ extra.value }}</span>
                </span>
              </div>
            </td>
          </tr>
          <tr v-if="!pagedLogs.length && !loading">
            <td colspan="6" class="empty">{{ t('components.logs.empty') }}</td>
          </tr>
        </tbody>
      </table>
      <p v-if="loading" class="empty">{{ t('components.logs.loading') }}</p>
    </section>

    <div class="logs-pagination">
      <span>{{ page }} / {{ totalPages }}</span>
      <div class="pagination-actions">
        <BaseButton variant="outline" size="sm" :disabled="page === 1 || loading" @click="prevPage">
          ‹
        </BaseButton>
        <BaseButton variant="outline" size="sm" :disabled="page >= totalPages || loading" @click="nextPage">
          ›
        </BaseButton>
      </div>
    </div>

    <!-- 金额明细弹窗 -->
    <BaseModal
      :open="costDetailModal.open"
      :title="t('components.logs.costDetail.title')"
      @close="closeCostDetailModal"
    >
      <div class="cost-detail-modal">
        <p class="metadata-secondary">{{ t('components.logs.summary.costScope') }}</p>
        <p v-if="costDetailModal.loading" class="cost-detail-loading">
          {{ t('components.logs.loading') }}
        </p>
        <div v-else-if="costDetailModal.data.length === 0" class="cost-detail-empty">
          {{ t('components.logs.costDetail.empty') }}
        </div>
        <ul v-else class="cost-detail-list">
          <li v-for="item in costDetailModal.data" :key="item.provider" class="cost-detail-item">
            <span class="cost-detail-item__name">{{ item.provider }}</span>
            <span class="cost-detail-item__value">
              {{ formatEstimatedCost(item.cost_total, item.total_requests, item.unpriced_requests) }}
              <small
                v-if="item.official_cost_total !== undefined && Math.abs(item.official_cost_total - item.cost_total) >= 0.005"
                class="metadata-secondary"
              >
                · {{ zh ? '官方' : 'Official' }} {{ formatCurrency(item.official_cost_total) }}
              </small>
              <small v-if="item.unpriced_requests" class="metadata-secondary"> · {{ t('components.logs.summary.unpriced', { count: item.unpriced_requests }) }}</small>
            </span>
          </li>
        </ul>
      </div>
    </BaseModal>

    <!-- Token 明细弹窗 -->
    <BaseModal
      :open="tokenDetailModal.open"
      :title="t('components.logs.tokenDetail.title')"
      @close="closeTokenDetailModal"
    >
      <div class="token-detail-modal">
        <p class="metadata-secondary">{{ t('components.logs.summary.tokenScope') }}</p>
        <div class="token-detail-list">
          <div class="token-detail-item">
            <span class="token-detail-item__name">{{ t('components.logs.tokenLabels.input') }}</span>
            <span class="token-detail-item__value">{{ formatTokenNumber(stats?.input_tokens) }}</span>
          </div>
          <div class="token-detail-item">
            <span class="token-detail-item__name">{{ t('components.logs.tokenLabels.output') }}</span>
            <span class="token-detail-item__value">{{ formatTokenNumber(stats?.output_tokens) }}</span>
          </div>
        </div>
      </div>
    </BaseModal>

    <!-- 请求详情弹窗 -->
    <BaseModal
      :open="logDetailModal.open"
      :title="t('components.logs.detail.title')"
      @close="closeDetailModal"
    >
      <div v-if="logDetailModal.item" class="log-detail-modal">
        <dl class="log-detail-grid">
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.time') }}</dt>
            <dd>{{ formatTime(logDetailModal.item.created_at) }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.platform') }}</dt>
            <dd>{{ logDetailModal.item.platform || '—' }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.provider') }}</dt>
            <dd>{{ logDetailModal.item.provider || '—' }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.requestedModel') }}</dt>
            <dd>{{ logDetailModal.item.requested_model || logDetailModal.item.model || '—' }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.upstreamModel') }}</dt>
            <dd>{{ logDetailModal.item.model || '—' }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.responseModel') }}</dt>
            <dd>{{ logDetailModal.item.response_model || t('components.logs.modelComparison.unknown') }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.modelMatch') }}</dt>
            <dd :class="['model-comparison', modelComparison(logDetailModal.item)]">{{ t(`components.logs.modelComparison.${modelComparison(logDetailModal.item)}`) }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.clientIp') }}</dt>
            <dd>{{ logDetailModal.item.client_ip || '—' }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.httpCode') }}</dt>
            <dd :class="['code', httpCodeClassForLog(logDetailModal.item)]">
              {{ isProcessingLog(logDetailModal.item) ? t('components.logs.status.processing') : (logDetailModal.item.http_code || '—') }}
            </dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.stream') }}</dt>
            <dd>{{ formatStream(logDetailModal.item.is_stream) }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.firstToken') }}</dt>
            <dd>{{ formatFirstTokenDuration(logDetailModal.item) }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.duration') }}</dt>
            <dd>{{ formatDuration(logDetailModal.item.duration_sec) }}</dd>
          </div>
          <div class="log-detail-field">
            <dt>{{ t('components.logs.table.relayKey') }}</dt>
            <dd>{{ logDetailModal.item.relay_key_name || logDetailModal.item.relay_key_id || '—' }}</dd>
          </div>
          <div class="log-detail-field" v-if="logDetailModal.item.relay_key_id">
            <dt>{{ t('components.logs.table.relayKeyId') }}</dt>
            <dd class="mono-text">{{ logDetailModal.item.relay_key_id }}</dd>
          </div>
          <div class="log-detail-field" v-if="logDetailModal.item.is_degraded">
            <dt>{{ t('components.logs.detail.degraded') }}</dt>
            <dd>{{ t('components.logs.detail.degradedYes') }}</dd>
          </div>
        </dl>
        <p class="metadata-secondary">{{ t('components.logs.modelComparison.hint') }}</p>
        <div class="log-detail-section">
          <h3>{{ t('components.logs.table.tokens') }}</h3>
          <div class="log-detail-tokens">
            <div class="log-detail-field">
              <dt>{{ t('components.logs.tokenLabels.input') }}</dt>
              <dd>{{ formatLogTokenNumber(logDetailModal.item, logDetailModal.item.input_tokens) }}</dd>
            </div>
            <div class="log-detail-field">
              <dt>{{ t('components.logs.tokenLabels.output') }}</dt>
              <dd>{{ formatLogTokenNumber(logDetailModal.item, logDetailModal.item.output_tokens) }}</dd>
            </div>
            <div class="log-detail-field">
              <dt>{{ t('components.logs.tokenLabels.reasoning') }}</dt>
              <dd>{{ formatLogTokenNumber(logDetailModal.item, logDetailModal.item.reasoning_tokens) }}</dd>
            </div>
            <div class="log-detail-field">
              <dt>{{ t('components.logs.tokenLabels.cacheWrite') }}</dt>
              <dd>{{ formatLogTokenNumber(logDetailModal.item, logDetailModal.item.cache_create_tokens) }}</dd>
            </div>
            <div class="log-detail-field">
              <dt>{{ t('components.logs.tokenLabels.cacheRead') }}</dt>
              <dd>{{ formatLogTokenNumber(logDetailModal.item, logDetailModal.item.cache_read_tokens) }}</dd>
            </div>
            <div class="log-detail-field" v-if="logDetailModal.item.has_pricing">
              <dt>{{ t('components.logs.tokenLabels.cost') }}</dt>
              <dd>
                {{ formatCurrency(logDetailModal.item.total_cost) }}
                <small
                  v-if="logDetailModal.item.official_cost !== undefined && Math.abs((logDetailModal.item.official_cost || 0) - (logDetailModal.item.total_cost || 0)) >= 0.0005"
                  class="metadata-secondary"
                >
                  ({{ zh ? '官方' : 'Official' }} {{ formatCurrency(logDetailModal.item.official_cost) }})
                </small>
              </dd>
            </div>
          </div>
        </div>
        <div v-if="logDetailModal.item.error_message" class="log-detail-section">
          <div class="log-detail-error-header">
            <h3>{{ t('components.logs.detail.errorTitle') }}</h3>
            <button type="button" class="log-detail-copy-btn" :class="{ failed: errorCopyFailed }" @click="copyErrorToClipboard">
              {{ errorCopyFailed ? t('components.logs.detail.copyFailed') : errorCopied ? t('components.logs.detail.copied') : t('components.logs.detail.copy') }}
            </button>
          </div>
          <pre class="log-detail-error">{{ logDetailModal.item.error_message }}</pre>
        </div>
      </div>
    </BaseModal>
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref, onMounted, watch, onUnmounted, onActivated, onDeactivated } from 'vue'
import { Events } from '@wailsio/runtime'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import BaseButton from '../common/BaseButton.vue'
import InfoTip from '../common/InfoTip.vue'
import BaseModal from '../common/BaseModal.vue'
import {
  fetchRequestLogs,
  fetchLogProviders,
  fetchLogStats,
  fetchProviderDailyStats,
  fetchRequestLogMaintenanceInfo,
  cleanupRequestLogs,
  saveRequestLogRetentionDays,
  type RequestLog,
  type LogStats,
  type LogStatsSeries,
  type LogPlatform,
  type ProviderDailyStat,
  type RequestLogMaintenanceInfo,
} from '../../services/logs'
import { fetchAppSettings } from '../../services/appSettings'
import { showToast } from '../../utils/toast'
import { copyText } from '../../utils/clipboard'
import {
  Chart,
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  Tooltip,
  Legend,
} from 'chart.js'
import type { ChartOptions } from 'chart.js'
import { Line } from 'vue-chartjs'

Chart.register(CategoryScale, LinearScale, PointElement, LineElement, Tooltip, Legend)

const { t, locale } = useI18n()
const zh = computed(() => locale.value.startsWith('zh'))
const route = useRoute()
const trendKey = 'logs-usage-trend-open'
const trendOpen = ref(localStorage.getItem(trendKey) === 'true')
watch(trendOpen, value => localStorage.setItem(trendKey, String(value)))

function routeFilters(): { platform: LogPlatform | ''; provider: string } {
  const { platform, provider } = route.query
  return {
    platform: platform === 'claude' || platform === 'codex' || platform === 'gemini' || platform === 'gpt-image' ? platform : '',
    provider: typeof provider === 'string' ? provider.trim() : '',
  }
}

const logs = ref<RequestLog[]>([])
const stats = ref<LogStats | null>(null)
const loading = ref(false)
const filters = reactive(routeFilters())
const page = ref(1)
const PAGE_SIZE = 15
const providerOptions = ref<string[]>([])
const statsSeries = computed<LogStatsSeries[]>(() => stats.value?.series ?? [])
const maintenanceInfo = ref<RequestLogMaintenanceInfo | null>(null)
const maintenanceLoading = ref(false)
const cleanupBusy = ref(false)
const saveRetentionBusy = ref(false)
const retentionDaysInput = ref(30)
const maintenanceMessage = ref('')
const maintenanceOpen = ref(false)
function openMaintenance() {
  maintenanceOpen.value = true
  void loadMaintenanceInfo()
}

// 金额明细弹窗状态
const costDetailModal = reactive<{
  open: boolean
  loading: boolean
  data: ProviderDailyStat[]
}>({
  open: false,
  loading: false,
  data: [],
})

// Token 明细弹窗状态
const tokenDetailModal = reactive<{
  open: boolean
}>({
  open: false,
})

// 请求详情弹窗状态
const logDetailModal = reactive<{
  open: boolean
  item: RequestLog | null
}>({
  open: false,
  item: null,
})

// 打开请求详情弹窗
const openDetailModal = (item: RequestLog) => {
  logDetailModal.item = item
  logDetailModal.open = true
}

// 关闭请求详情弹窗
const closeDetailModal = () => {
  logDetailModal.open = false
  logDetailModal.item = null
  errorCopied.value = false
  errorCopyFailed.value = false
}

// 错误信息一键复制
const errorCopied = ref(false)
const errorCopyFailed = ref(false)

const copyErrorToClipboard = async () => {
  const message = logDetailModal.item?.error_message
  if (!message) {
    return
  }
  try {
    await copyText(message)
    errorCopyFailed.value = false
    errorCopied.value = true
    setTimeout(() => {
      errorCopied.value = false
    }, 2000)
  } catch (error) {
    console.error('failed to copy error message', error)
    errorCopied.value = false
    errorCopyFailed.value = true
    showToast(t('components.logs.detail.copyFailed'), 'error')
    setTimeout(() => {
      errorCopyFailed.value = false
    }, 2000)
  }
}

// 打开金额明细弹窗
const successRate = computed(() => {
  let total = 0
  let successful = 0
  for (const row of costDetailModal.data) {
    total += row.total_requests
    successful += row.successful_requests
  }
  return total ? (successful / total * 100).toFixed(1) + '%' : '—'
})

const openCostDetailModal = () => { costDetailModal.open = true }

const loadDailyStats = async () => {
  costDetailModal.loading = !costDetailModal.data.length

  try {
    const stats = await fetchProviderDailyStats(filters.platform)
    // Keep unpriced and free requests visible in the estimate breakdown.
    costDetailModal.data = (stats ?? [])
      .filter(item => item.total_requests > 0)
      .sort((a, b) => b.cost_total - a.cost_total)
  } catch (error) {
    costDetailModal.data = []
    console.error('failed to load provider daily stats', error)
  } finally {
    costDetailModal.loading = false
  }
}

// 关闭金额明细弹窗
const closeCostDetailModal = () => {
  costDetailModal.open = false
}

// 打开 Token 明细弹窗
const openTokenDetailModal = () => {
  tokenDetailModal.open = true
}

// 关闭 Token 明细弹窗
const closeTokenDetailModal = () => {
  tokenDetailModal.open = false
}

const maintenanceStats = computed(() => {
  const info = maintenanceInfo.value
  return [
    {
      label: t('components.logs.maintenance.totalRows'),
      value: info ? formatNumber(info.total_rows) : '—',
    },
    {
      label: t('components.logs.maintenance.expiredRows'),
      value: info ? formatNumber(info.expired_rows) : '—',
    },
    {
      label: t('components.logs.maintenance.databaseSize'),
      value: info ? formatBytes(info.database_size_bytes) : '—',
    },
    {
      label: t('components.logs.maintenance.walSize'),
      value: info ? formatBytes(info.wal_size_bytes) : '—',
    },
    {
      label: t('components.logs.maintenance.oldest'),
      value: info?.oldest_created_at || '—',
    },
    {
      label: t('components.logs.maintenance.cutoff'),
      value: info?.cutoff || '—',
    },
  ]
})

const normalizeRetentionDays = (value: number) => {
  if (!Number.isFinite(value)) return 30
  return Math.min(Math.max(Math.floor(value), 0), 3650)
}

const loadMaintenanceInfo = async () => {
  maintenanceLoading.value = true
  maintenanceMessage.value = ''
  try {
    const info = await fetchRequestLogMaintenanceInfo(0)
    maintenanceInfo.value = info
    retentionDaysInput.value = info?.retention_days ?? retentionDaysInput.value
  } catch (error) {
    console.error('failed to load request log maintenance info', error)
    maintenanceMessage.value = t('components.logs.maintenance.loadFailed')
  } finally {
    maintenanceLoading.value = false
  }
}

const saveRetentionDays = async () => {
  saveRetentionBusy.value = true
  maintenanceMessage.value = ''
  try {
    const nextDays = normalizeRetentionDays(retentionDaysInput.value)
    retentionDaysInput.value = nextDays
    await saveRequestLogRetentionDays(nextDays)
    await loadMaintenanceInfo()
    maintenanceMessage.value = t('components.logs.maintenance.saveSuccess')
  } catch (error) {
    console.error('failed to save request log retention days', error)
    maintenanceMessage.value = t('components.logs.maintenance.saveFailed')
  } finally {
    saveRetentionBusy.value = false
  }
}

const cleanupExpiredLogs = async () => {
  const days = normalizeRetentionDays(retentionDaysInput.value)
  if (days <= 0) return
  if (!window.confirm(t('components.logs.maintenance.cleanupConfirm', { days }))) {
    return
  }
  cleanupBusy.value = true
  maintenanceMessage.value = ''
  try {
    const result = await cleanupRequestLogs(days)
    await Promise.all([loadMaintenanceInfo(), loadDashboard()])
    maintenanceMessage.value = t('components.logs.maintenance.cleanupSuccess', {
      count: formatNumber(result.deleted_rows),
    })
  } catch (error) {
    console.error('failed to cleanup request logs', error)
    maintenanceMessage.value = t('components.logs.maintenance.cleanupFailed')
  } finally {
    cleanupBusy.value = false
  }
}

const parseLogDate = (value?: string) => {
  if (!value) return null
  const localMatch = value.match(/^(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2}):(\d{2})$/)
  if (localMatch) {
    const [, year, month, day, hour, minute, second] = localMatch
    const parsed = new Date(
      Number(year),
      Number(month) - 1,
      Number(day),
      Number(hour),
      Number(minute),
      Number(second),
    )
    if (!Number.isNaN(parsed.getTime())) {
      return parsed
    }
  }
  const normalize = value.replace(' ', 'T')
  const attempts = [`${normalize}`, `${normalize}Z`, value]
  for (const candidate of attempts) {
    const parsed = new Date(candidate)
    if (!Number.isNaN(parsed.getTime())) {
      return parsed
    }
  }
  const match = value.match(/^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2}:\d{2}) ([+-]\d{4}) UTC$/)
  if (match) {
    const [, day, time, zone] = match
    const zoneFormatted = `${zone.slice(0, 3)}:${zone.slice(3)}`
    const parsed = new Date(`${day}T${time}${zoneFormatted}`)
    if (!Number.isNaN(parsed.getTime())) {
      return parsed
    }
  }
  return null
}

const chartData = computed(() => {
  const series = statsSeries.value
  return {
    labels: series.map((item) => formatSeriesLabel(item.day)),
    datasets: [
      {
        label: t('components.logs.tokenLabels.cost'),
        data: series.map((item) => item.total_requests > 0 && item.unpriced_requests >= item.total_requests ? null : item.total_cost ?? 0),
        borderColor: '#f97316',
        backgroundColor: 'rgba(249, 115, 22, 0.2)',
        tension: 0.3,
        fill: false,
        yAxisID: 'yCost',
      },
      {
        label: t('components.logs.tokenLabels.input'),
        data: series.map((item) => item.input_tokens ?? 0),
        borderColor: '#34d399',
        backgroundColor: 'rgba(52, 211, 153, 0.25)',
        tension: 0.35,
        fill: true,
      },
      {
        label: t('components.logs.tokenLabels.output'),
        data: series.map((item) => item.output_tokens ?? 0),
        borderColor: '#60a5fa',
        backgroundColor: 'rgba(96, 165, 250, 0.2)',
        tension: 0.35,
        fill: true,
      },
      {
        label: t('components.logs.tokenLabels.reasoning'),
        data: series.map((item) => item.reasoning_tokens ?? 0),
        borderColor: '#f472b6',
        backgroundColor: 'rgba(244, 114, 182, 0.2)',
        tension: 0.35,
        fill: true,
      },
      {
        label: t('components.logs.tokenLabels.cacheWrite'),
        data: series.map((item) => item.cache_create_tokens ?? 0),
        borderColor: '#fbbf24',
        backgroundColor: 'rgba(251, 191, 36, 0.2)',
        tension: 0.35,
        fill: false,
      },
      {
        label: t('components.logs.tokenLabels.cacheRead'),
        data: series.map((item) => item.cache_read_tokens ?? 0),
        borderColor: '#38bdf8',
        backgroundColor: 'rgba(56, 189, 248, 0.15)',
        tension: 0.35,
        fill: false,
      },
    ],
  }
})

const chartOptions: ChartOptions<'line'> = {
  responsive: true,
  maintainAspectRatio: false,
  interaction: {
    mode: 'index',
    intersect: false,
  },
  plugins: {
    legend: {
      labels: {
        color: '#78879b',
        font: {
          size: 12,
          weight: 500,
        },
      },
    },
  },
  scales: {
    x: {
      grid: { display: false },
      ticks: { color: '#94a3b8' },
    },
    y: {
      beginAtZero: true,
      ticks: { color: '#94a3b8' },
      grid: { color: 'rgba(148, 163, 184, 0.2)' },
    },
    yCost: {
      position: 'right',
      beginAtZero: true,
      grid: { drawOnChartArea: false },
      ticks: {
        color: '#8492a6',
        callback: (value: string | number) => {
          const numeric = typeof value === 'number' ? value : Number(value)
          if (Number.isNaN(numeric)) return '$0'
          if (numeric >= 1) return `$${numeric.toFixed(2)}`
          return `$${numeric.toFixed(4)}`
        },
      },
    },
  },
}
const formatSeriesLabel = (value?: string) => {
  if (!value) return ''
  const parsed = parseLogDate(value)
  if (parsed) {
    return `${padHour(parsed.getHours())}:00`
  }
  const match = value.match(/(\d{2}):(\d{2})/)
  if (match) {
    return `${match[1]}:${match[2]}`
  }
  return value
}

const pollIntervalSec = ref(30)
const busyPollIntervalSec = ref(3)
const hasProcessing = computed(() => logs.value.some(item => item.status === 'processing'))
const currentInterval = computed(() => (hasProcessing.value ? busyPollIntervalSec.value : pollIntervalSec.value))
const countdown = ref(currentInterval.value)
let timer: number | undefined

// 有/无活动请求时在快慢档之间切换，几秒内生效
watch(hasProcessing, () => {
  countdown.value = currentInterval.value
})

const resetTimer = () => {
  countdown.value = currentInterval.value
}

const startCountdown = () => {
  stopCountdown()
  timer = window.setInterval(() => {
    if (countdown.value <= 1) {
      countdown.value = currentInterval.value
      requestDashboardRefresh()
    } else {
      countdown.value -= 1
    }
  }, 1000)
}

const stopCountdown = () => {
  if (timer) {
    clearInterval(timer)
    timer = undefined
  }
}

const normalizeProviderName = (value: string) => value.trim()

const syncProviderOptionsFromLogs = (items: RequestLog[]) => {
  if (!items.length) return
  const merged = new Set(providerOptions.value.map(normalizeProviderName).filter(Boolean))
  for (const item of items) {
    const name = normalizeProviderName(item.provider ?? '')
    if (name) {
      merged.add(name)
    }
  }
  const next = Array.from(merged)
  next.sort((a, b) => a.localeCompare(b))
  providerOptions.value = next
}

const loadLogs = async () => {
  loading.value = true
  try {
    const data = await fetchRequestLogs({
      platform: filters.platform,
      provider: filters.provider,
      limit: 200,
    })
    logs.value = data ?? []
    page.value = Math.min(page.value, totalPages.value)
  } catch (error) {
    console.error('failed to load request logs', error)
  } finally {
    loading.value = false
  }
}

const loadStats = async () => {
  try {
    const data = await fetchLogStats(filters.platform)
    stats.value = data ?? null
  } catch (error) {
    stats.value = null
    console.error('failed to load log stats', error)
  }
}

const loadDashboard = async () => {
  await Promise.all([loadLogs(), loadStats(), loadDailyStats(), loadProviderOptions()])
  syncProviderOptionsFromLogs(logs.value)
}

// 同一时间只保留一个刷新：上一次未完成时只记一次待刷新，避免短间隔/慢网络下请求堆积
let dashboardInFlight = false
let dashboardPending = false
const requestDashboardRefresh = () => {
  if (dashboardInFlight) {
    dashboardPending = true
    return
  }
  dashboardInFlight = true
  void loadDashboard().finally(() => {
    dashboardInFlight = false
    if (dashboardPending) {
      dashboardPending = false
      requestDashboardRefresh()
    }
  })
}

// 后端在中转请求开始/结束时推送事件：立即刷新（进行中的请求会把轮询切到快速档），
// 不必等慢速轮询周期才发现新请求。短时间内的多个事件合并为一次刷新。
const REQUEST_LOG_CHANGED_EVENT = 'request-log:changed'
let requestEventTimer: number | undefined
let unsubscribeRequestEvents: (() => void) | undefined
const handleRequestLogChanged = () => {
  if (requestEventTimer) return
  requestEventTimer = window.setTimeout(() => {
    requestEventTimer = undefined
    resetTimer()
    requestDashboardRefresh()
  }, 300)
}
const subscribeRequestEvents = () => {
  if (unsubscribeRequestEvents) return
  try {
    unsubscribeRequestEvents = Events.On(REQUEST_LOG_CHANGED_EVENT, handleRequestLogChanged)
  } catch (error) {
    console.error('failed to subscribe request log events', error)
  }
}
const unsubscribeRequestEventsNow = () => {
  unsubscribeRequestEvents?.()
  unsubscribeRequestEvents = undefined
  if (requestEventTimer) {
    clearTimeout(requestEventTimer)
    requestEventTimer = undefined
  }
}

const loadPollIntervals = async () => {
  try {
    const s = await fetchAppSettings()
    const slow = Number(s?.log_refresh_interval_sec)
    const fast = Number(s?.log_fast_refresh_interval_sec)
    pollIntervalSec.value = slow > 0 ? slow : 30
    busyPollIntervalSec.value = fast > 0 ? fast : 3
  } catch (error) {
    console.error('failed to load poll intervals', error)
  }
  countdown.value = currentInterval.value
}

const pagedLogs = computed(() => {
  const start = (page.value - 1) * PAGE_SIZE
  return logs.value.slice(start, start + PAGE_SIZE)
})

const totalPages = computed(() => Math.max(1, Math.ceil(logs.value.length / PAGE_SIZE)))

const applyFilters = () => {
  page.value = 1
  requestDashboardRefresh()
  resetTimer()
}

const refreshLogs = () => {
  requestDashboardRefresh()
}

const manualRefresh = () => {
  resetTimer()
  requestDashboardRefresh()
}

const nextPage = () => {
  if (page.value < totalPages.value) {
    page.value += 1
  }
}

const prevPage = () => {
  if (page.value > 1) {
    page.value -= 1
  }
}

const padHour = (num: number) => num.toString().padStart(2, '0')

const formatTime = (value?: string) => {
  const date = parseLogDate(value)
  if (!date) return value || '—'
  return `${date.getFullYear()}-${padHour(date.getMonth() + 1)}-${padHour(date.getDate())} ${padHour(date.getHours())}:${padHour(date.getMinutes())}:${padHour(date.getSeconds())}`
}

const formatShortTime = (value?: string) => {
  const date = parseLogDate(value)
  if (!date) return value || '—'
  return `${padHour(date.getMonth() + 1)}-${padHour(date.getDate())} ${padHour(date.getHours())}:${padHour(date.getMinutes())}:${padHour(date.getSeconds())}`
}

const formatStream = (value?: boolean | number) => {
  const isOn = value === true || value === 1
  return isOn ? t('components.logs.streamOn') : t('components.logs.streamOff')
}

const formatDuration = (value?: number) => {
  if (!value || Number.isNaN(value)) return '—'
  return `${value.toFixed(2)}s`
}

const modelComparison = (item: RequestLog) => {
  const requested = item.requested_model || item.model
  if (!requested || !item.response_model) return 'unavailable'
  return requested === item.response_model ? 'same' : 'different'
}

const isProcessingLog = (item: RequestLog) => item.status === 'processing'

const formatFirstTokenDuration = (item: RequestLog) => {
  if (isProcessingLog(item)) {
    // 处理中：已产出首 token 就实时显示，尚未产出仍显示 —
    return item.first_token_duration_sec ? formatDuration(item.first_token_duration_sec) : '—'
  }
  return formatDuration(item.first_token_duration_sec)
}

const httpCodeClass = (code: number) => {
  if (code >= 500) return 'http-server-error'
  if (code >= 400) return 'http-client-error'
  if (code >= 300) return 'http-redirect'
  if (code >= 200) return 'http-success'
  return 'http-info'
}

const httpCodeClassForLog = (item: RequestLog) => {
  if (isProcessingLog(item)) return 'http-processing'
  return httpCodeClass(item.http_code)
}

const durationColor = (value?: number) => {
  if (!value || Number.isNaN(value)) return 'neutral'
  if (value < 2) return 'fast'
  if (value < 5) return 'medium'
  return 'slow'
}

const durationColorForLog = (item: RequestLog, value?: number) => {
  if (isProcessingLog(item)) return 'neutral'
  return durationColor(value)
}

const formatNumber = (value?: number) => {
  if (value === undefined || value === null) return '—'
  return value.toLocaleString()
}

const formatBytes = (value?: number) => {
  if (!value || value <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let size = value
  let unitIndex = 0
  while (size >= 1024 && unitIndex < units.length - 1) {
    size /= 1024
    unitIndex++
  }
  const decimals = unitIndex === 0 || size >= 100 ? 0 : 1
  return `${size.toFixed(decimals)} ${units[unitIndex]}`
}

/**
 * 格式化 token 数值，支持 k/M/B 单位换算
 * @author sm
 */
const formatTokenNumber = (value?: number) => {
  if (value === undefined || value === null) return '—'

  if (value >= 1_000_000_000) {
    return `${(value / 1_000_000_000).toFixed(2)}B`
  }
  if (value >= 1_000_000) {
    return `${(value / 1_000_000).toFixed(2)}M`
  }
  if (value >= 1_000) {
    return `${(value / 1_000).toFixed(2)}k`
  }

  return value.toLocaleString()
}

const formatLogTokenNumber = (item: RequestLog, value?: number) => {
  if (isProcessingLog(item)) return '—'
  return formatTokenNumber(value)
}

const tokenExtras = (item: RequestLog) => {
  if (isProcessingLog(item)) return []
  return [
    { key: 'reasoning', value: item.reasoning_tokens },
    { key: 'cacheWrite', value: item.cache_create_tokens },
    { key: 'cacheRead', value: item.cache_read_tokens },
  ]
    .filter((extra) => (extra.value ?? 0) > 0)
    .map((extra) => ({
      key: extra.key,
      label: t(`components.logs.tokenLabels.${extra.key}`),
      value: formatTokenNumber(extra.value),
    }))
}

const tokenTooltip = (item: RequestLog) => {
  const rows: Array<[string, number | undefined]> = [
    ['input', item.input_tokens],
    ['output', item.output_tokens],
    ['reasoning', item.reasoning_tokens],
    ['cacheWrite', item.cache_create_tokens],
    ['cacheRead', item.cache_read_tokens],
  ]
  return rows
    .map(([key, value]) => `${t(`components.logs.tokenLabels.${key}`)}: ${formatLogTokenNumber(item, value)}`)
    .join('\n')
}

const modelTooltip = (item: RequestLog) => [
  `${t('components.logs.table.requestedModel')}: ${item.requested_model || item.model || '—'}`,
  `${t('components.logs.table.responseModel')}: ${item.response_model || t('components.logs.modelComparison.unknown')}`,
].join('\n')

/**
 * 计算缓存命中率
 * @param cacheRead 缓存读取 token 数
 * @param inputTokens 输入 token 数
 * @returns 命中率百分比字符串
 * @author sm
 */
const formatCacheHitRate = (cacheRead?: number, inputTokens?: number) => {
  const read = cacheRead ?? 0
  const input = inputTokens ?? 0
  const total = input

  if (total <= 0) return '—'

  const rate = Math.min(1, read / total) * 100
  return `${rate.toFixed(1)}%`
}

const formatCurrency = (value?: number) => {
  if (value === undefined || value === null || Number.isNaN(value)) {
    return '—'
  }
  if (value > 0 && value < 0.0001) return '<$0.0001'
  if (value >= 1) {
    return `$${value.toFixed(2)}`
  }
  if (value >= 0.01) {
    return `$${value.toFixed(3)}`
  }
  return `$${value.toFixed(4)}`
}

const formatEstimatedCost = (value: number | undefined, requests: number, unpriced = 0) => {
  if (requests > 0 && unpriced >= requests) return '—'
  return formatCurrency(value)
}

const loadProviderOptions = async () => {
  try {
    const platform = filters.platform
    const list = await fetchLogProviders(platform)
    if (platform !== filters.platform) return
    providerOptions.value = (list ?? []).map(normalizeProviderName).filter(Boolean)
    providerOptions.value.sort((a, b) => a.localeCompare(b))
  } catch (error) {
    console.error('failed to load provider options', error)
  }
}

const changePlatform = () => {
  filters.provider = ''
  void loadProviderOptions()
}

watch(() => [route.path, route.query.platform, route.query.provider], () => {
  if (route.path !== '/logs') return
  Object.assign(filters, routeFilters())
  page.value = 1
  requestDashboardRefresh()
})

let activatedOnce = false

onMounted(() => {
  subscribeRequestEvents()
  requestDashboardRefresh()
  startCountdown()
  void loadPollIntervals()
  window.addEventListener('app-settings-updated', loadPollIntervals)
})

onActivated(() => {
  subscribeRequestEvents()
  // keep-alive 首次挂载也会触发 activated，此时 onMounted 已在加载
  if (activatedOnce) {
    // 离开期间可能错过事件，回到页面时补一次刷新
    requestDashboardRefresh()
  }
  activatedOnce = true
  startCountdown()
})

onDeactivated(() => {
  stopCountdown()
  unsubscribeRequestEventsNow()
})

onUnmounted(() => {
  stopCountdown()
  unsubscribeRequestEventsNow()
  window.removeEventListener('app-settings-updated', loadPollIntervals)
})
</script>

<style scoped>
.maintenance-header {
  display: flex;
  justify-content: space-between;
  gap: 1rem;
  align-items: flex-start;
  margin-bottom: 0.85rem;
}

.maintenance-header p {
  margin: 0.25rem 0 0;
  color: #64748b;
  font-size: 0.85rem;
}

.maintenance-actions,
.retention-control {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  flex-wrap: wrap;
}

.maintenance-body {
  display: flex;
  flex-direction: column;
  gap: 0.75rem;
}

.retention-control span {
  color: #475569;
  font-size: 0.85rem;
  font-weight: 500;
}

.retention-input {
  width: 96px;
}

.maintenance-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(145px, 1fr));
  gap: 0.5rem;
}

.maintenance-stat {
  border: 1px solid rgba(148, 163, 184, 0.18);
  border-radius: 8px;
  padding: 0.65rem 0.75rem;
  background: rgba(255, 255, 255, 0.7);
  min-width: 0;
}

.maintenance-stat span {
  display: block;
  color: #64748b;
  font-size: 0.75rem;
  margin-bottom: 0.25rem;
}

.maintenance-stat strong {
  display: block;
  color: #0f172a;
  font-size: 0.92rem;
  font-weight: 600;
  overflow-wrap: anywhere;
}

.maintenance-warning,
.maintenance-message {
  margin: 0;
  font-size: 0.85rem;
}

.maintenance-warning {
  color: #b45309;
}

.maintenance-message {
  color: #2563eb;
}

html.dark .maintenance-stat strong {
  color: rgba(248, 250, 252, 0.95);
}

html.dark .maintenance-header p,
html.dark .retention-control span,
html.dark .maintenance-stat span {
  color: rgba(203, 213, 225, 0.78);
}

html.dark .maintenance-stat {
  border-color: rgba(148, 163, 184, 0.18);
  background: rgba(30, 41, 59, 0.65);
}

html.dark .maintenance-warning {
  color: #fbbf24;
}

html.dark .maintenance-message {
  color: #93c5fd;
}

@media (max-width: 768px) {
  .maintenance-header {
    flex-direction: column;
  }
}

/* 弹窗内容 */
.cost-detail-modal {
  min-height: 120px;
}
.cost-detail-loading,
.cost-detail-empty {
  text-align: center;
  color: #64748b;
  padding: 2rem 0;
}
html.dark .cost-detail-loading,
html.dark .cost-detail-empty {
  color: #94a3b8;
}
.cost-detail-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 0.75rem;
}
.cost-detail-item {
  display: flex;
  justify-content: space-between;
  align-items: center;
  padding: 0.75rem 1rem;
  background: rgba(148, 163, 184, 0.08);
  border-radius: 8px;
  transition: background 0.15s ease;
}
.cost-detail-item:hover {
  background: rgba(148, 163, 184, 0.12);
}
html.dark .cost-detail-item {
  background: rgba(148, 163, 184, 0.12);
}
html.dark .cost-detail-item:hover {
  background: rgba(148, 163, 184, 0.18);
}
.cost-detail-item__name {
  font-weight: 500;
  color: #1e293b;
}
html.dark .cost-detail-item__name {
  color: #f1f5f9;
}
.cost-detail-item__value {
  font-weight: 600;
  color: #f97316;
  font-variant-numeric: tabular-nums;
}

/* 请求详情弹窗 */
.log-detail-row {
  cursor: pointer;
}
.log-detail-row:hover {
  background: rgba(148, 163, 184, 0.08);
}
.error-flag {
  margin-left: 6px;
  font-size: 0.8rem;
  cursor: help;
}
/* 详情弹窗内容允许选中复制（弹窗头部的关闭按钮等不受影响） */
.log-detail-modal {
  min-width: 0;
  width: 100%;
  max-width: 640px;
  font-variant-numeric: tabular-nums;
  display: flex;
  flex-direction: column;
  gap: 1rem;
  user-select: text;
  -webkit-user-select: text;
  cursor: auto;
}
.log-detail-error-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 0.5rem;
  /* 弹窗空间不足时允许 h3 收缩，保住按钮完整显示 */
  min-width: 0;
}
.log-detail-error-header h3 {
  margin: 0;
  min-width: 0;
  overflow-wrap: anywhere;
}
.log-detail-copy-btn {
  border: 1px solid rgba(148, 163, 184, 0.35);
  border-radius: 6px;
  background: transparent;
  color: var(--mac-text-secondary);
  font-size: 0.72rem;
  font-weight: 600;
  padding: 4px 10px;
  cursor: pointer;
  user-select: none;
  -webkit-user-select: none;
  flex-shrink: 0;
  /* 内容完整可见：不裁切、不压缩 */
  white-space: nowrap;
  overflow: visible;
  height: auto;
  min-height: 0;
  line-height: 1.4;
}
.log-detail-copy-btn:hover {
  background: rgba(148, 163, 184, 0.15);
  color: var(--mac-text);
}
.log-detail-copy-btn.failed {
  color: #f87171;
  border-color: rgba(248, 113, 113, 0.45);
}
.log-detail-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(160px, 100%), 1fr));
  gap: 0.6rem 1rem;
  margin: 0;
}
.log-detail-field dt {
  font-size: 0.7rem;
  font-weight: 600;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--mac-text-secondary);
  margin-bottom: 2px;
}
.log-detail-field dd {
  margin: 0;
  font-size: 0.9rem;
  color: var(--mac-text);
  word-break: break-all;
  white-space: normal;
}
.mono-text {
  font-family: 'SFMono-Regular', Menlo, Consolas, monospace;
  font-size: 0.8rem;
}
.log-detail-section h3 {
  font-size: 0.78rem;
  font-weight: 700;
  text-transform: uppercase;
  letter-spacing: 0.05em;
  color: var(--mac-text-secondary);
  margin: 0 0 0.5rem;
}
.log-detail-tokens {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(160px, 100%), 1fr));
  gap: 0.6rem 1rem;
}
.log-detail-error {
  margin: 0;
  padding: 0.75rem 1rem;
  background: rgba(248, 113, 113, 0.08);
  border: 1px solid rgba(248, 113, 113, 0.25);
  border-radius: 8px;
  color: #f87171;
  font-family: 'SFMono-Regular', Menlo, Consolas, monospace;
  font-size: 0.78rem;
  line-height: 1.5;
  white-space: pre-wrap;
  word-break: break-all;
  max-height: 260px;
  overflow-y: auto;
}

/* Token 弹窗 */
.token-detail-modal {
  min-height: 80px;
}
.token-detail-list {
  display: flex;
  flex-direction: column;
  gap: 0.75rem;
}
.token-detail-item {
  display: flex;
  justify-content: space-between;
  align-items: center;
  padding: 0.75rem 1rem;
  background: rgba(148, 163, 184, 0.08);
  border-radius: 8px;
  transition: background 0.15s ease;
}
.token-detail-item:hover {
  background: rgba(148, 163, 184, 0.12);
}
html.dark .token-detail-item {
  background: rgba(148, 163, 184, 0.12);
}
html.dark .token-detail-item:hover {
  background: rgba(148, 163, 184, 0.18);
}
.token-detail-item__name {
  font-weight: 500;
  color: #1e293b;
}
html.dark .token-detail-item__name {
  color: #f1f5f9;
}
.token-detail-item__value {
  font-weight: 600;
  color: #34d399;
  font-variant-numeric: tabular-nums;
}

.logs-page { gap: 10px; font-variant-numeric: tabular-nums; }
.logs-header, .refresh-indicator { align-items: center; gap: 8px; flex-wrap: wrap; }
.logs-header h1 { font-size: 18px; font-weight: 600; margin: 0; }
.refresh-indicator, .metadata-secondary { font-size: 12px; color: var(--mac-text-secondary); }
.metrics {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  border: 1px solid var(--mac-border);
  border-radius: var(--card-radius);
  background: var(--mac-surface);
  padding: 8px 12px;
  white-space: nowrap;
  overflow-x: auto;
  font-size: 12px;
  color: var(--mac-text-secondary);
}
.metrics strong { color: var(--mac-text); font-size: 14px; margin: 0 4px; }
.metrics button { font: inherit; font-variant-numeric: inherit; color: inherit; border: none; background: none; cursor: pointer; padding: 0; }
.metrics button:hover strong { color: var(--mac-accent); }
.logs-chart { height: 150px; padding: 4px; box-sizing: border-box; position: relative; }
.logs-filter-row, .logs-filter-row .filter-fields { gap: 8px; align-items: center; }
.logs-filter-row .filter-fields { grid-template-columns: repeat(auto-fit, minmax(min(190px, 100%), 1fr)); min-width: min(200px, 100%); }
.logs-filter-row .filter-field { flex-wrap: nowrap; font-size: 13px; }
.logs-filter-row .filter-field select { width: 0; min-width: 0; }
.logs-filter-row :is(select, input, button) { height: var(--control-height); min-height: var(--control-height); }
.logs-table td, .logs-table th { height: 36px; padding: 3px 8px; box-sizing: border-box; }
.logs-table .stacked-cell .cell-primary, .token-cell div { display: inline-flex; align-items: center; gap: 4px; }
.cell-secondary, .timing-split, .token-extras { color: var(--mac-text-secondary); margin-left: 5px; font-size: 11px; }
.stream-tag.compact { padding: 0 5px; margin-left: 4px; font-size: 10px; }
.token-cell .token-extra { display: inline-flex; gap: 3px; }
.token-cell .token-value { font-family: var(--font-mono); font-size: 12px; }
.mismatch, .degraded { padding: 2px 5px; border-radius: 4px; font-weight: 600; }
.model-comparison.different, .mismatch { color: #92400e; background: #f59e0b26; }
.degraded { color: #b91c1c; background: #ef444422; margin-left: 4px; }
html.dark .model-comparison.different, html.dark .mismatch { color: #fbbf24; }
html.dark .degraded { color: #fca5a5; }
@media (max-width: 680px) {
  .metrics {
    flex-wrap: wrap;
    white-space: normal;
    gap: 8px 14px;
  }
  .logs-filter-row {
    flex-direction: column;
    align-items: stretch;
  }
  .logs-filter-row .filter-fields {
    width: 100%;
    grid-template-columns: 1fr 1fr;
  }
  .logs-filter-row .filter-field {
    flex-direction: column;
    align-items: stretch;
    gap: 4px;
  }
  .logs-filter-row .filter-field select {
    width: 100%;
  }
  .logs-filter-row .filter-actions,
  .logs-filter-row .filter-actions button {
    width: 100%;
  }
}
</style>
