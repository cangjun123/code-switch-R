<script setup lang="ts">
import { ref, computed, onMounted, onActivated } from 'vue'
import { useI18n } from 'vue-i18n'
import { TestEndpoints } from '../../../bindings/codeswitch/services/speedtestservice'
import type { EndpointLatency } from '../../../bindings/codeswitch/services/models'
import { fetchAllProviderEndpoints } from '../../services/endpointSync'
import { showToast } from '../../utils/toast'
import BaseButton from '../common/BaseButton.vue'

const { t, locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))

interface Endpoint {
  url: string
  result: EndpointLatency | null
  testing: boolean
  source: 'manual' | 'claude' | 'codex' | 'gemini'
  providerName?: string
}

const newUrl = ref('')
const endpoints = ref<Endpoint[]>([
  { url: 'https://api.anthropic.com', result: null, testing: false, source: 'manual' },
  { url: 'https://api.openai.com', result: null, testing: false, source: 'manual' },
])
const isTesting = ref(false)
const isLoadingProviders = ref(false)
const syncError = ref('')
const sortByLatency = ref(false)

const endpointCount = computed(() => endpoints.value.length)

const displayedEndpoints = computed(() => {
  if (!sortByLatency.value) return endpoints.value
  return [...endpoints.value].sort((a, b) => {
    const la = a.result?.latency ?? Number.POSITIVE_INFINITY
    const lb = b.result?.latency ?? Number.POSITIVE_INFINITY
    return la - lb
  })
})

function addEndpoint() {
  const raw = newUrl.value.trim()
  if (!raw) return

  try {
    new URL(raw)
  } catch {
    showToast(isZh.value ? '请输入合法的 http(s):// URL' : 'Invalid URL format', 'warning')
    return
  }

  if (endpoints.value.some((e) => e.url === raw)) {
    showToast(isZh.value ? '该端点已在列表中' : 'Endpoint already exists', 'warning')
    return
  }

  endpoints.value.unshift({
    url: raw,
    result: null,
    testing: false,
    source: 'manual',
  })
  newUrl.value = ''
}

function removeEndpoint(url: string) {
  const idx = endpoints.value.findIndex((e) => e.url === url)
  if (idx >= 0) endpoints.value.splice(idx, 1)
}

async function runTest() {
  if (isTesting.value || endpoints.value.length === 0) return
  isTesting.value = true

  endpoints.value.forEach((e) => {
    e.testing = true
    e.result = null
  })

  try {
    const urls = endpoints.value.map((e) => e.url)
    const results = await TestEndpoints(urls, 10)
    results.forEach((result) => {
      const endpoint = endpoints.value.find((e) => e.url === result.url)
      if (endpoint) {
        endpoint.result = result
        endpoint.testing = false
      }
    })
  } catch (e) {
    console.error('Test failed:', e)
    endpoints.value.forEach((ep) => {
      ep.testing = false
    })
  } finally {
    isTesting.value = false
  }
}

function getLatencyColor(latency: number | null | undefined): string {
  if (latency == null) return '#ef4444'
  if (latency < 300) return '#10b981'
  if (latency < 500) return '#f59e0b'
  if (latency < 800) return '#f97316'
  return '#ef4444'
}

function getLatencyText(result: EndpointLatency | null): string {
  if (!result) return '—'
  if (result.latency == null) {
    return result.error || t('speedtest.failed')
  }
  return `${result.latency} ms`
}

async function syncProviderEndpoints() {
  isLoadingProviders.value = true
  syncError.value = ''

  try {
    const providerEndpoints = await fetchAllProviderEndpoints()
    const manualEndpoints = endpoints.value.filter((ep) => ep.source === 'manual')
    const manualUrls = new Set(manualEndpoints.map((ep) => ep.url))
    const prevResults = new Map(endpoints.value.map((ep) => [ep.url, ep.result]))

    const uniqueProviderEndpoints = providerEndpoints.filter((ep) => !manualUrls.has(ep.url))
    const syncedEndpoints: Endpoint[] = uniqueProviderEndpoints.map((ep) => ({
      url: ep.url,
      result: prevResults.get(ep.url) ?? null,
      testing: false,
      source: ep.source,
      providerName: ep.providerName,
    }))

    endpoints.value = [...manualEndpoints, ...syncedEndpoints]
  } catch (error) {
    console.error('同步供应商端点失败:', error)
    syncError.value = t('speedtest.syncError')
  } finally {
    isLoadingProviders.value = false
  }
}

let mountedOnce = false
onMounted(async () => {
  await syncProviderEndpoints()
  mountedOnce = true
})

onActivated(() => {
  if (!mountedOnce) return
  void syncProviderEndpoints()
})
</script>

<template>
  <div class="main-shell">
    <div class="speedtest-page">
      <header class="speed-header">
        <div class="speed-title-wrap">
          <h1 class="page-title">{{ t('sidebar.speedtest') }}</h1>
          <span class="speed-sub">{{ isZh ? '从云端网关服务器并发探测各上游端点网络延迟' : 'Measure latency from gateway server to upstream hosts' }}</span>
        </div>
        <div class="speed-header-actions">
          <div class="legend-inline">
            <span><i style="background:#10b981"></i>&lt;300ms</span>
            <span><i style="background:#f59e0b"></i>300-500ms</span>
            <span><i style="background:#f97316"></i>500-800ms</span>
            <span><i style="background:#ef4444"></i>&gt;800ms</span>
          </div>
          <button
            type="button"
            class="ghost-icon"
            :class="{ rotating: isLoadingProviders }"
            :disabled="isLoadingProviders"
            :title="t('speedtest.syncButton')"
            @click="syncProviderEndpoints"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">
              <path d="M21.5 2v6h-6M2.5 22v-6h6M2 11.5a10 10 0 0 1 18.8-4.3M22 12.5a10 10 0 0 1-18.8 4.2" />
            </svg>
          </button>
          <BaseButton type="button" :disabled="isTesting || endpointCount === 0" @click="runTest">
            ⚡ {{ isTesting ? t('speedtest.testing') : t('speedtest.start') }} ({{ endpointCount }})
          </BaseButton>
        </div>
      </header>

      <div class="add-bar">
        <input
          v-model="newUrl"
          type="url"
          class="base-input mono"
          :placeholder="t('speedtest.placeholder')"
          @keyup.enter="addEndpoint"
        />
        <BaseButton variant="outline" type="button" :disabled="!newUrl.trim()" @click="addEndpoint">
          + {{ t('speedtest.add') }}
        </BaseButton>
        <button
          type="button"
          class="secondary-btn"
          :class="{ active: sortByLatency }"
          @click="sortByLatency = !sortByLatency"
        >
          {{ isZh ? (sortByLatency ? '已按延迟排序' : '按延迟排序') : 'Sort by Latency' }}
        </button>
      </div>

      <div v-if="syncError" class="error-strip">{{ syncError }}</div>

      <div class="mac-panel table-wrap">
        <div v-if="displayedEndpoints.length === 0" class="empty-box">
          {{ t('speedtest.empty') }}
        </div>
        <table v-else class="speed-table">
          <thead>
            <tr>
              <th>{{ isZh ? '来源渠道' : 'Provider' }}</th>
              <th>Endpoint URL</th>
              <th>{{ isZh ? '网关实测延迟' : 'Latency' }}</th>
              <th class="col-right"></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="ep in displayedEndpoints" :key="ep.url">
              <td>
                <span v-if="ep.providerName" class="source-pill" :class="`src-${ep.source}`">
                  {{ ep.providerName }}
                </span>
                <span v-else class="source-pill manual">{{ isZh ? '手动添加' : 'Manual' }}</span>
              </td>
              <td class="mono url-cell">{{ ep.url }}</td>
              <td class="mono tabular">
                <span v-if="ep.testing" class="testing-text">{{ t('speedtest.testing') }}...</span>
                <span
                  v-else-if="ep.result"
                  class="latency-badge"
                  :style="{ color: getLatencyColor(ep.result.latency) }"
                >
                  <i class="lat-dot" :style="{ background: getLatencyColor(ep.result.latency) }"></i>
                  {{ getLatencyText(ep.result) }}
                </span>
                <span v-else class="muted-dash">—</span>
              </td>
              <td class="col-right">
                <button type="button" class="remove-mini" @click="removeEndpoint(ep.url)">✕</button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>
  </div>
</template>

<style scoped>
.speedtest-page {
  width: 100%;
  max-width: var(--page-max-width);
  margin: 0 auto;
  padding: var(--page-padding-y) var(--page-padding-x) 28px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  box-sizing: border-box;
}

.speed-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
}

.speed-title-wrap {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 10px;
}

.page-title {
  margin: 0;
  font-size: 18px;
  font-weight: 600;
}

.speed-sub {
  font-size: 12px;
  color: var(--mac-text-secondary);
}

.speed-header-actions {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.legend-inline {
  display: inline-flex;
  align-items: center;
  gap: 10px;
  font-size: 11.5px;
  color: var(--mac-text-secondary);
  margin-right: 4px;
}

.legend-inline span {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.legend-inline i,
.lat-dot {
  display: inline-block;
  width: 7px;
  height: 7px;
  border-radius: 50%;
}

.add-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.add-bar .base-input {
  flex: 1;
  min-width: 200px;
}

.secondary-btn.active {
  border-color: var(--mac-accent);
  color: var(--mac-accent);
}

.error-strip {
  padding: 8px 12px;
  border-radius: 7px;
  background: rgba(239, 68, 68, 0.1);
  border: 1px solid rgba(239, 68, 68, 0.25);
  color: #ef4444;
  font-size: 12px;
}

.table-wrap {
  overflow-x: auto;
}

.speed-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 12.5px;
}

.speed-table th,
.speed-table td {
  padding: 8px 12px;
  border-bottom: 1px solid var(--mac-divider);
  text-align: left;
  vertical-align: middle;
}

.speed-table th {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--mac-text-secondary);
  background: var(--mac-surface-strong);
}

.speed-table tbody tr:last-child td {
  border-bottom: none;
}

.speed-table tbody tr:hover {
  background: var(--mac-surface-hover);
}

.url-cell {
  word-break: break-all;
}

.source-pill {
  display: inline-flex;
  align-items: center;
  height: 20px;
  padding: 0 7px;
  border-radius: 5px;
  font-size: 11.5px;
  font-weight: 600;
  background: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
  white-space: nowrap;
}

.src-codex { color: #10b981; }
.src-claude { color: #d97706; }
.src-gemini { color: #2563eb; }
.source-pill.manual { color: var(--mac-text-secondary); font-weight: 500; }

.tabular {
  font-variant-numeric: tabular-nums;
}

.latency-badge {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-weight: 600;
  white-space: nowrap;
}

.testing-text,
.muted-dash {
  color: var(--mac-text-secondary);
}

.col-right {
  text-align: right !important;
  width: 44px;
}

.remove-mini {
  width: 24px;
  height: 24px;
  padding: 0;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--mac-text-secondary);
  cursor: pointer;
}

.remove-mini:hover {
  color: #ef4444;
  background: rgba(239, 68, 68, 0.1);
}

.empty-box {
  padding: 24px;
  text-align: center;
  color: var(--mac-text-secondary);
}
</style>
