<script setup lang="ts">
import { computed, ref, onMounted, onUnmounted, onActivated, onDeactivated, nextTick } from 'vue'
import { useI18n } from 'vue-i18n'
import { Call } from '@wailsio/runtime'
import { copyText } from '../../utils/clipboard'
import { showToast } from '../../utils/toast'
import BaseModal from '../common/BaseModal.vue'
import BaseButton from '../common/BaseButton.vue'

interface ConsoleLog {
  timestamp: string
  level: string
  message: string
}

const { t, locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))

const logs = ref<ConsoleLog[]>([])
const autoScroll = ref(true)
const paused = ref(false)
const levelFilter = ref<'ALL' | 'ERROR' | 'WARN' | 'INFO'>('ALL')
const keyword = ref('')
const loading = ref(false)
const logsContainer = ref<HTMLElement>()
const showConfirmClear = ref(false)
let refreshInterval: number | null = null
let loadingLogs = false
let lastLogSignature = ''

const maxRenderedLogs = 400
const maxCopyLogs = 1000

const filteredLogs = computed(() => {
  const lvl = levelFilter.value
  const q = keyword.value.trim().toLowerCase()
  return logs.value.slice(-maxRenderedLogs).filter((item) => {
    if (lvl !== 'ALL' && item.level?.toUpperCase() !== lvl) return false
    if (q && !item.message.toLowerCase().includes(q)) return false
    return true
  })
})

const loadLogs = async () => {
  if (loadingLogs || paused.value) return
  loadingLogs = true
  try {
    const result = (await Call.ByName('codeswitch/services.ConsoleService.GetRecentLogs', maxRenderedLogs)) as ConsoleLog[]
    const signature = getLogsSignature(result)
    if (signature === lastLogSignature) return

    lastLogSignature = signature
    logs.value = result

    if (autoScroll.value) {
      await nextTick()
      scrollToBottom()
    }
  } catch (error) {
    console.error('加载运行日志失败:', error)
  } finally {
    loadingLogs = false
  }
}

const confirmClearLogs = async () => {
  showConfirmClear.value = false
  try {
    await Call.ByName('codeswitch/services.ConsoleService.ClearLogs')
    logs.value = []
    lastLogSignature = ''
    showToast(isZh.value ? '运行日志缓冲已清空' : 'Logs cleared', 'success')
  } catch (error) {
    showToast((error as Error).message, 'error')
  }
}

const scrollToBottom = () => {
  if (logsContainer.value) {
    window.requestAnimationFrame(() => {
      if (logsContainer.value) {
        logsContainer.value.scrollTop = logsContainer.value.scrollHeight
      }
    })
  }
}

const getLogsSignature = (items: ConsoleLog[]) => {
  const last = items[items.length - 1]
  if (!last) return '0'
  return `${items.length}|${last.timestamp}|${last.level}|${last.message.length}|${last.message.slice(-80)}`
}

const formatTimestamp = (timestamp: string) => {
  const date = new Date(timestamp)
  if (Number.isNaN(date.getTime())) return timestamp
  return date.toLocaleTimeString('zh-CN', { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

const getLevelClass = (level: string) => {
  switch (level?.toUpperCase()) {
    case 'ERROR':
      return 'log-error'
    case 'WARN':
      return 'log-warn'
    default:
      return 'log-info'
  }
}

const formatLogLine = (log: ConsoleLog) => `[${formatTimestamp(log.timestamp)}] [${log.level}] ${log.message}`.trimEnd()

const copyFilteredLogs = async () => {
  if (!filteredLogs.value.length) return
  try {
    await copyText(filteredLogs.value.map(formatLogLine).join('\n'))
    showToast(isZh.value ? `已复制当前 ${filteredLogs.value.length} 条日志` : 'Copied visible logs', 'success')
  } catch {
    showToast(isZh.value ? '复制失败' : 'Copy failed', 'error')
  }
}

const copyRecentMaxLogs = async () => {
  try {
    const result = (await Call.ByName('codeswitch/services.ConsoleService.GetRecentLogs', maxCopyLogs)) as ConsoleLog[]
    if (!result.length) return
    await copyText(result.map(formatLogLine).join('\n'))
    showToast(isZh.value ? `已复制最近 ${result.length} 条日志` : `Copied ${result.length} logs`, 'success')
  } catch {
    showToast(isZh.value ? '复制失败' : 'Copy failed', 'error')
  }
}

const startPolling = () => {
  stopPolling()
  refreshInterval = window.setInterval(loadLogs, 1200)
}

const stopPolling = () => {
  if (refreshInterval) {
    clearInterval(refreshInterval)
    refreshInterval = null
  }
}

let mountedOnce = false
onMounted(async () => {
  loading.value = true
  await loadLogs()
  loading.value = false
  mountedOnce = true
  startPolling()
})

onActivated(() => {
  if (!mountedOnce) return
  void loadLogs()
  startPolling()
})

onDeactivated(() => {
  stopPolling()
})

onUnmounted(() => {
  stopPolling()
})
</script>

<template>
  <div class="console-shell">
    <header class="console-toolbar">
      <div class="toolbar-left">
        <h1 class="page-title">{{ t('sidebar.console') }}</h1>
        <select v-model="levelFilter" class="mac-select level-filter">
          <option value="ALL">{{ isZh ? '全部等级' : 'All Levels' }}</option>
          <option value="ERROR">ERROR</option>
          <option value="WARN">WARN</option>
          <option value="INFO">INFO</option>
        </select>
        <input
          v-model="keyword"
          type="text"
          class="base-input keyword-input"
          :placeholder="isZh ? '过滤日志关键字...' : 'Filter logs...'"
        />
      </div>

      <div class="toolbar-right">
        <label class="auto-scroll-toggle">
          <input type="checkbox" v-model="autoScroll" />
          <span>{{ isZh ? '自动滚动' : 'Auto-scroll' }}</span>
        </label>
        <button type="button" class="secondary-btn" @click="paused = !paused">
          {{ paused ? (isZh ? '▶ 继续' : 'Resume') : (isZh ? '⏸ 暂停' : 'Pause') }}
        </button>
        <button type="button" class="secondary-btn" :disabled="filteredLogs.length === 0" @click="copyFilteredLogs">
          {{ isZh ? '复制筛选' : 'Copy Visible' }}
        </button>
        <button type="button" class="secondary-btn" :disabled="logs.length === 0" @click="copyRecentMaxLogs">
          {{ isZh ? '复制近 1000 条' : 'Copy 1000' }}
        </button>
        <button type="button" class="secondary-btn danger-btn" @click="showConfirmClear = true">
          {{ isZh ? '清空' : 'Clear' }}
        </button>
      </div>
    </header>

    <div class="console-container">
      <div v-if="loading" class="empty-state">
        <span>{{ isZh ? '加载运行日志中...' : 'Loading runtime logs...' }}</span>
      </div>

      <div v-else ref="logsContainer" class="console-content">
        <div v-if="filteredLogs.length === 0" class="empty-state">
          <span>{{ isZh ? '暂无匹配的运行日志' : 'No matching runtime logs' }}</span>
        </div>

        <div
          v-for="(log, index) in filteredLogs"
          :key="`${log.timestamp}-${index}`"
          class="log-entry"
          :class="getLevelClass(log.level)"
        >
          <span class="log-timestamp">{{ formatTimestamp(log.timestamp) }}</span>
          <span class="log-level">{{ log.level }}</span>
          <span class="log-message">{{ log.message }}</span>
        </div>
      </div>
    </div>

    <BaseModal
      :open="showConfirmClear"
      :title="isZh ? '清空运行日志缓冲' : 'Clear Runtime Logs'"
      variant="confirm"
      @close="showConfirmClear = false"
    >
      <div class="confirm-body">
        <p>{{ isZh ? '确定清空服务端内存中的运行日志缓冲吗？（不影响请求日志数据库）' : 'Clear in-memory runtime log buffer?' }}</p>
      </div>
      <template #footer>
        <BaseButton variant="outline" type="button" @click="showConfirmClear = false">
          {{ t('common.cancel') }}
        </BaseButton>
        <BaseButton variant="danger" type="button" @click="confirmClearLogs">
          {{ isZh ? '确认清空' : 'Clear' }}
        </BaseButton>
      </template>
    </BaseModal>
  </div>
</template>

<style scoped>
.console-shell {
  width: 100%;
  max-width: var(--page-max-width);
  height: 100vh;
  height: 100dvh;
  margin: 0 auto;
  padding: var(--page-padding-y) var(--page-padding-x) 18px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  box-sizing: border-box;
}

.console-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  flex-shrink: 0;
}

.toolbar-left,
.toolbar-right {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.page-title {
  margin: 0;
  font-size: 18px;
  font-weight: 600;
}

.level-filter {
  min-width: 108px;
}

.keyword-input {
  width: 210px;
}

.auto-scroll-toggle {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 13px;
  color: var(--mac-text-secondary);
  cursor: pointer;
  user-select: none;
}

.danger-btn:hover {
  border-color: #ef4444;
  color: #ef4444;
}

.console-container {
  flex: 1;
  min-height: 0;
  overflow: hidden;
  border: 1px solid var(--mac-border);
  border-radius: var(--card-radius);
  display: flex;
  flex-direction: column;
}

.console-content {
  flex: 1;
  overflow-y: auto;
  padding: 10px 14px;
  font-family: var(--font-mono);
  font-size: 12px;
  line-height: 1.5;
  background: #13161d;
  color: #dbe2ef;
  user-select: text;
}

html.dark .console-content {
  background: #0c0f14;
}

.log-entry {
  display: flex;
  gap: 10px;
  padding: 2px 0;
  border-bottom: 1px solid rgba(255, 255, 255, 0.035);
  align-items: flex-start;
  user-select: text;
}

.log-entry:last-child {
  border-bottom: none;
}

.log-timestamp {
  flex-shrink: 0;
  color: #7c8598;
  font-variant-numeric: tabular-nums;
}

.log-level {
  flex-shrink: 0;
  width: 46px;
  font-weight: 700;
}

.log-info .log-level { color: #34d399; }
.log-warn .log-level { color: #fbbf24; }
.log-error .log-level { color: #f87171; }
.log-error .log-message { color: #fecaca; }

.log-message {
  flex: 1;
  white-space: pre-wrap;
  word-break: break-word;
}

.empty-state {
  flex: 1;
  min-height: 160px;
  display: grid;
  place-items: center;
  color: #8b94a7;
  font-size: 13px;
}

@media (max-width: 768px) {
  .console-shell {
    height: calc(100vh - 44px);
    height: calc(100dvh - 44px);
    padding: 10px 12px calc(12px + env(safe-area-inset-bottom, 0px));
  }

  .toolbar-left {
    width: 100%;
  }

  .keyword-input {
    flex: 1;
    width: auto;
    min-width: 0;
  }
}
</style>
