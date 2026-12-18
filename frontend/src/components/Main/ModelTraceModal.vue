<template>
  <BaseModal :open="open" :title="t('components.main.modelTrace.title')" @close="$emit('close')">
    <div class="modeltrace-body">
      <!-- 第一步：选择要检测的模型（支持 16 家族切换 + 实时搜索） -->
      <div class="modeltrace-section">
        <div class="modeltrace-header-row">
          <p class="modeltrace-label">
            {{ t('components.main.modelTrace.selectModel') }}
            <span class="modeltrace-provider">· {{ providerName }}</span>
          </p>
          <input
            v-model="searchQuery"
            type="text"
            class="modeltrace-search-input"
            :disabled="verifying"
            :placeholder="t('components.main.modelTrace.searchPlaceholder')"
          />
        </div>

        <!-- 家族筛选条（输入搜索词时自动跨全库检索） -->
        <div v-if="familyTabs.length > 1" class="modeltrace-family-tabs">
          <button
            v-for="fam in familyTabs"
            :key="fam.id"
            type="button"
            :disabled="verifying"
            :class="['family-tab-pill', { active: !isSearching && selectedFamily === fam.id }]"
            @click="selectFamily(fam.id)"
          >
            {{ fam.label }}
            <span class="family-tab-count">{{ fam.count }}</span>
          </button>
        </div>

        <div class="modeltrace-model-grid">
          <button
            v-for="model in filteredModels"
            :key="model.id"
            type="button"
            :disabled="verifying"
            :class="['modeltrace-model-chip', `family-${model.family}`, { selected: selectedModel === model.id }]"
            @click="selectModel(model)"
          >
            {{ model.displayName || model.id }}
          </button>
          <p v-if="filteredModels.length === 0" class="modeltrace-empty">
            {{ t('components.main.modelTrace.noModelMatch') }}
          </p>
        </div>

        <!-- 可选：实际请求模型名覆盖（用于上游自定义别名，如 deepseek-chat） -->
        <div class="modeltrace-override-row">
          <label class="override-label">
            <span>{{ t('components.main.modelTrace.requestModelLabel') }}</span>
            <input
              v-model="customRequestModel"
              type="text"
              class="modeltrace-override-input"
              :disabled="verifying"
              :placeholder="selectedModel ? `${t('components.main.modelTrace.requestModelDefaultPrefix')}: ${selectedModel}` : t('components.main.modelTrace.requestModelPlaceholder')"
            />
          </label>
        </div>
      </div>

      <!-- 实时进度（检测过程中） -->
      <div v-if="verifying && progress" class="modeltrace-progress">
        <div class="progress-steps">
          <div
            v-for="step in progressSteps"
            :key="step.key"
            :class="['progress-step', {
              active: step.active,
              done: step.done
            }]"
          >
            <span class="step-dot"></span>
            <span class="step-label">{{ step.label }}</span>
          </div>
        </div>
        <div class="progress-detail">
          <span class="progress-detail-text" :key="progress.detail">{{ progress.detail }}</span>
          <span class="progress-elapsed">{{ elapsedLabel }}</span>
        </div>
        <!-- 模型实时生成内容（小窗滚动展示，证明模型确实在生成而非卡住） -->
        <div ref="streamBoxRef" class="stream-box" aria-live="off">
          <span v-if="streamText" class="stream-text">{{ streamText }}</span>
          <span v-else class="stream-placeholder">
            <span class="stream-pulse-dot"></span>
            {{ t('components.main.modelTrace.waitingStream') }}
          </span>
        </div>
      </div>

      <!-- 检测结果 -->
      <div v-if="result" class="modeltrace-result">
        <!-- 判定横幅 -->
        <div v-if="result.verdict === 'match'" class="modeltrace-verdict verdict-match">
          <span class="verdict-icon">✓</span>
          <div class="verdict-text">
            <p class="verdict-title">{{ t('components.main.modelTrace.match') }}</p>
            <p class="verdict-detail">
              {{ t('components.main.modelTrace.matchDetail', {
                model: result.topModelName || result.topModel,
                probability: formatProbability(result.topProbability)
              }) }}
            </p>
          </div>
        </div>
        <div v-else-if="result.verdict === 'mismatch'" class="modeltrace-verdict verdict-mismatch">
          <span class="verdict-icon">⚠</span>
          <div class="verdict-text">
            <p class="verdict-title">{{ t('components.main.modelTrace.mismatch') }}</p>
            <p class="verdict-detail">
              {{ t('components.main.modelTrace.mismatchDetail', {
                expected: result.expectedModel,
                actual: result.topModelName || result.topModel,
                probability: formatProbability(result.topProbability)
              }) }}
            </p>
          </div>
        </div>
        <div v-else class="modeltrace-verdict verdict-error">
          <span class="verdict-icon">✕</span>
          <div class="verdict-text">
            <p class="verdict-title">{{ t('components.main.modelTrace.error') }}</p>
            <p class="verdict-detail">{{ result.message }}</p>
          </div>
        </div>

        <!-- 概率分布（仅成功时展示 top 6） -->
        <template v-if="result.success && result.probabilities?.length">
          <p class="modeltrace-label">{{ t('components.main.modelTrace.distributionTitle') }}</p>
          <div class="modeltrace-bars">
            <div
              v-for="item in topProbabilities"
              :key="item.model"
              :class="['modeltrace-bar-row', {
                'is-expected': isExpectedBar(item.model, result.expectedModel),
                'is-top': item.model === result.topModel
              }]"
            >
              <span class="bar-model">{{ item.displayName || item.model }}</span>
              <div class="bar-track">
                <div
                  class="bar-fill"
                  :class="item.model === result.topModel ? 'fill-top' : 'fill-normal'"
                  :style="{ width: barWidth(item.probability) }"
                ></div>
              </div>
              <span class="bar-value">{{ formatProbability(item.probability) }}</span>
            </div>
          </div>
          <div class="modeltrace-meta">
            <span>{{ t('components.main.modelTrace.validNumbers') }}: {{ result.validNumberCount }}</span>
            <span>{{ t('components.main.modelTrace.attempts') }}: {{ result.attempts }}</span>
            <span>{{ t('components.main.modelTrace.latency') }}: {{ result.latencyMs }}ms</span>
          </div>
        </template>
      </div>
    </div>

    <template #footer>
      <BaseButton variant="outline" type="button" @click="$emit('close')">
        {{ t('components.main.modelTrace.close') }}
      </BaseButton>
      <BaseButton
        v-if="result?.success"
        variant="outline"
        type="button"
        :disabled="verifying"
        @click="handleVerify"
      >
        {{ t('components.main.modelTrace.retry') }}
      </BaseButton>
      <BaseButton
        v-if="!result?.success"
        type="button"
        variant="primary"
        :disabled="!selectedModel || verifying"
        @click="handleVerify"
      >
        <span v-if="verifying" class="btn-spinner"></span>
        {{ verifying ? t('components.main.modelTrace.verifying') : t('components.main.modelTrace.verify') }}
      </BaseButton>
    </template>
  </BaseModal>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseButton from '../common/BaseButton.vue'
import BaseModal from '../common/BaseModal.vue'
import {
  getSupportedModels,
  verifyProviderModelCustom,
  subscribeProgress,
  subscribeStream,
  type ModelTraceModelOption,
  type ModelTraceResult,
  type ModelTraceProgress,
} from '../../services/modeltrace'
import { extractErrorMessage } from '../../utils/error'

const props = defineProps<{
  open: boolean
  platform: string
  providerId: number
  providerName: string
}>()

defineEmits<{ (e: 'close'): void }>()

const { t } = useI18n()

const models = ref<ModelTraceModelOption[]>([])
const selectedFamily = ref('all')
const searchQuery = ref('')
const selectedModel = ref('')
const customRequestModel = ref('')
const verifying = ref(false)
const result = ref<ModelTraceResult | null>(null)
const requestSeq = ref(0)
const progress = ref<ModelTraceProgress | null>(null)
const activeSessionId = ref('')
const activeRequest = ref<{ providerId: number; expectedModel: string } | null>(null)

const defaultFamilyForPlatform = (platform: string): string => {
  const p = (platform || '').toLowerCase()
  if (p === 'codex') return 'gpt'
  if (p === 'claude' || p === 'claude-code') return 'claude'
  if (p === 'gemini') return 'gemini'
  return 'all'
}

const isSearching = computed(() => searchQuery.value.trim().length > 0)

const familyTabs = computed(() => {
  const counts = new Map<string, { label: string; count: number }>()
  for (const m of models.value) {
    const existing = counts.get(m.family)
    if (existing) {
      existing.count += 1
    } else {
      counts.set(m.family, { label: m.familyName || m.family.toUpperCase(), count: 1 })
    }
  }
  const tabs: Array<{ id: string; label: string; count: number }> = [
    { id: 'all', label: t('components.main.modelTrace.allFamilies'), count: models.value.length },
  ]
  for (const [id, info] of counts.entries()) {
    tabs.push({ id, label: info.label, count: info.count })
  }
  return tabs
})

const filteredModels = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  if (q) {
    return models.value.filter(
      (m) =>
        m.id.toLowerCase().includes(q) ||
        (m.displayName || '').toLowerCase().includes(q) ||
        (m.familyName || '').toLowerCase().includes(q) ||
        m.family.toLowerCase().includes(q),
    )
  }
  if (selectedFamily.value === 'all') {
    return models.value
  }
  return models.value.filter((m) => m.family === selectedFamily.value)
})

const selectFamily = (famId: string) => {
  selectedFamily.value = famId
  searchQuery.value = ''
}

function selectModel(model: ModelTraceModelOption) {
  if (isSearching.value) selectedFamily.value = model.family
  selectedModel.value = model.id
}

watch(filteredModels, (list) => {
  if (selectedModel.value && !list.some(model => model.id === selectedModel.value)) {
    selectedModel.value = ''
  }
})

watch([selectedFamily, selectedModel, customRequestModel], ([, model], [, previousModel]) => {
  result.value = null
  if (previousModel && previousModel !== model) customRequestModel.value = ''
})

const normalizeAliasForHighlight = (id: string): string => {
  const lower = (id || '').trim().toLowerCase().split('/').pop() || ''
  if (lower === 'gpt-6.1-sol') return 'gpt-6-astra'
  const noDate = lower.replace(/-202\d{5}$/, '')
  const claudeMatch = noDate.match(/^(claude-[a-z]+-\d+)-(\d+)$/)
  if (claudeMatch) {
    return `${claudeMatch[1]}.${claudeMatch[2]}`
  }
  return noDate
}

const isExpectedBar = (barModelId: string, expectedModelId: string): boolean => {
  if (!barModelId || !expectedModelId) return false
  return normalizeAliasForHighlight(barModelId) === normalizeAliasForHighlight(expectedModelId)
}

const unsubscribeProgress = subscribeProgress((event) => {
  if (activeSessionId.value) {
    if (event.sessionId !== activeSessionId.value) return
    progress.value = event
    return
  }
  const request = activeRequest.value
  if (!request) return
  if (event.providerId !== request.providerId || event.expectedModel !== request.expectedModel) return
  activeSessionId.value = event.sessionId
  progress.value = event
})
onUnmounted(() => unsubscribeProgress())

const streamText = ref('')
const streamBoxRef = ref<HTMLElement | null>(null)

const unsubscribeStream = subscribeStream((event) => {
  if (activeSessionId.value) {
    if (event.sessionId !== activeSessionId.value) return
  } else {
    const req = activeRequest.value
    if (!req) return
    const matches =
      (event.providerId === req.providerId && event.expectedModel === req.expectedModel) ||
      event.sessionId.startsWith(`mt-${req.providerId}-`)
    if (!matches) return
    activeSessionId.value = event.sessionId
  }

  streamText.value += event.chunk
  if (streamText.value.length > 10000) {
    streamText.value = streamText.value.slice(-10000)
  }
  requestAnimationFrame(() => {
    const box = streamBoxRef.value
    if (box) box.scrollTop = box.scrollHeight
  })
})
onUnmounted(() => unsubscribeStream())

const progressSteps = computed(() => {
  if (!progress.value) return []
  const order = ['sending', 'received', 'done'] as const
  const labels: Record<string, string> = {
    sending: t('components.main.modelTrace.stepSending'),
    received: t('components.main.modelTrace.stepReceived'),
    done: t('components.main.modelTrace.stepDone'),
  }
  const completedByStage: Record<string, number> = {
    sending: 1,
    retrying: 1,
    received: 2,
    done: 3,
    failed: 3,
  }
  const completed = completedByStage[progress.value.stage] ?? 1
  return order.map((key, index) => ({
    key,
    label: labels[key],
    done: index < completed,
    active: index === completed,
  }))
})

const localElapsedMs = ref(0)
let elapsedTimer: number | null = null

const elapsedLabel = computed(() =>
  `${(Math.max(localElapsedMs.value, progress.value?.elapsedMs ?? 0) / 1000).toFixed(1)}s`,
)

const startElapsedTimer = () => {
  stopElapsedTimer()
  localElapsedMs.value = 0
  const startedAt = Date.now()
  elapsedTimer = window.setInterval(() => {
    localElapsedMs.value = Date.now() - startedAt
  }, 100)
}

const stopElapsedTimer = () => {
  if (elapsedTimer !== null) {
    window.clearInterval(elapsedTimer)
    elapsedTimer = null
  }
}

onUnmounted(() => stopElapsedTimer())

watch(
  () => props.open,
  async (open) => {
    const seq = ++requestSeq.value
    stopElapsedTimer()
    localElapsedMs.value = 0
    result.value = null
    verifying.value = false
    progress.value = null
    activeSessionId.value = ''
    activeRequest.value = null
    streamText.value = ''
    searchQuery.value = ''
    customRequestModel.value = ''
    if (!open) return
    if (models.value.length === 0) {
      try {
        const supported = await getSupportedModels()
        if (seq !== requestSeq.value) return
        models.value = supported
      } catch (error) {
        console.error('Failed to load supported models', error)
      }
    }
    if (seq !== requestSeq.value) return
    const targetFam = defaultFamilyForPlatform(props.platform)
    const hasTargetFam = targetFam === 'all' || models.value.some((m) => m.family === targetFam)
    selectedFamily.value = hasTargetFam ? targetFam : 'all'
  },
  { immediate: true },
)

const topProbabilities = computed(() =>
  (result.value?.probabilities ?? []).slice(0, 6),
)

const formatProbability = (value: number) => `${(value * 100).toFixed(1)}%`

const barWidth = (probability: number) => `${Math.min(1, Math.max(0, probability)) * 100}%`

const handleVerify = async () => {
  if (!selectedModel.value || verifying.value) return
  verifying.value = true
  result.value = null
  progress.value = null
  activeSessionId.value = ''
  streamText.value = ''
  activeRequest.value = { providerId: props.providerId, expectedModel: selectedModel.value }
  startElapsedTimer()
  const seq = ++requestSeq.value
  try {
    const response = await verifyProviderModelCustom(
      props.platform,
      props.providerId,
      selectedModel.value,
      customRequestModel.value,
    )
    if (seq !== requestSeq.value) return
    result.value = response
  } catch (error) {
    if (seq !== requestSeq.value) return
    result.value = {
      success: false,
      message: extractErrorMessage(error),
      expectedModel: selectedModel.value,
      expectedMatched: false,
      topModel: '',
      topModelName: '',
      topProbability: 0,
      verdict: 'error',
      validNumberCount: 0,
      attempts: 0,
      latencyMs: 0,
      probabilities: [],
    }
  } finally {
    if (seq === requestSeq.value) {
      verifying.value = false
      activeSessionId.value = ''
      activeRequest.value = null
      stopElapsedTimer()
    }
  }
}
</script>

<style scoped>
.modeltrace-body {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.modeltrace-section {
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.modeltrace-header-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.modeltrace-label {
  font-size: 13px;
  font-weight: 600;
  color: var(--mac-text, #1f2937);
  margin: 0;
}

.modeltrace-provider {
  font-weight: 400;
  opacity: 0.7;
}

.modeltrace-search-input {
  width: 210px;
  max-width: 100%;
  padding: 5px 10px;
  border-radius: 8px;
  border: 1px solid rgba(15, 23, 42, 0.16);
  background: rgba(15, 23, 42, 0.03);
  color: var(--mac-text, #1f2937);
  font-size: 12px;
  outline: none;
  transition: border-color 0.15s ease;
}

.modeltrace-search-input:focus {
  border-color: #0a84ff;
}

html.dark .modeltrace-search-input {
  border-color: rgba(255, 255, 255, 0.18);
  background: rgba(255, 255, 255, 0.06);
}

.modeltrace-family-tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  max-height: 92px;
  overflow-y: auto;
}

.family-tab-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 0 8px;
  border-radius: 999px;
  border: 1px solid rgba(15, 23, 42, 0.12);
  background: transparent;
  color: var(--mac-text, #374151);
  font-size: 11.5px;
  cursor: pointer;
  opacity: 0.78;
  transition: all 0.15s ease;
}

.family-tab-pill:hover {
  opacity: 1;
  border-color: rgba(15, 23, 42, 0.3);
}

.family-tab-pill.active {
  opacity: 1;
  font-weight: 600;
  background: rgba(10, 132, 255, 0.12);
  border-color: rgba(10, 132, 255, 0.45);
  color: #0a84ff;
}

.family-tab-count {
  font-size: 10.5px;
  opacity: 0.7;
}

html.dark .family-tab-pill {
  border-color: rgba(255, 255, 255, 0.16);
}

.modeltrace-model-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  max-height: 96px;
  overflow-y: auto;
  padding: 2px 2px 4px;
}

.modeltrace-empty {
  margin: 8px 0;
  font-size: 12px;
  opacity: 0.6;
}

.modeltrace-model-chip {
  padding: 0 9px;
  max-width: 100%;
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
  border-radius: 999px;
  border: 1px solid rgba(15, 23, 42, 0.18);
  background: rgba(15, 23, 42, 0.04);
  color: var(--mac-text, #1f2937);
  font-size: 12.5px;
  cursor: pointer;
  transition: all 0.15s ease;
}

.modeltrace-model-chip:hover {
  border-color: rgba(15, 23, 42, 0.4);
}

.modeltrace-model-chip.selected {
  background: rgba(10, 132, 255, 0.14);
  border-color: #0a84ff;
  color: #0a84ff;
  font-weight: 600;
}

.modeltrace-model-chip.family-claude.selected {
  background: rgba(217, 119, 87, 0.14);
  border-color: #d97757;
  color: #d97757;
}

.modeltrace-model-chip.family-gemini.selected {
  background: rgba(139, 92, 246, 0.14);
  border-color: #8b5cf6;
  color: #8b5cf6;
}

.modeltrace-model-chip.family-deepseek.selected {
  background: rgba(37, 99, 235, 0.14);
  border-color: #3b82f6;
  color: #3b82f6;
}

html.dark .modeltrace-model-chip {
  border-color: rgba(255, 255, 255, 0.2);
  background: rgba(255, 255, 255, 0.06);
}

.modeltrace-override-row {
  margin-top: 2px;
}

.override-label {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
  color: var(--mac-text-secondary, #6b7280);
}

.override-label > span {
  white-space: nowrap;
}

.modeltrace-override-input {
  flex: 1;
  min-width: 0;
  padding: 5px 10px;
  border-radius: 8px;
  border: 1px solid rgba(15, 23, 42, 0.14);
  background: rgba(15, 23, 42, 0.02);
  color: var(--mac-text, #1f2937);
  font-size: 12px;
  outline: none;
}

.modeltrace-override-input:focus {
  border-color: #0a84ff;
}

html.dark .modeltrace-override-input {
  border-color: rgba(255, 255, 255, 0.16);
  background: rgba(255, 255, 255, 0.04);
}

.modeltrace-search-input,
.modeltrace-override-input,
.family-tab-pill,
.modeltrace-model-chip {
  height: 28px;
  box-sizing: border-box;
}


/* ===== 实时进度 ===== */
.modeltrace-progress {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 14px 14px 12px;
  border-radius: 10px;
  background: rgba(10, 132, 255, 0.06);
  border: 1px solid rgba(10, 132, 255, 0.18);
}

html.dark .modeltrace-progress {
  background: rgba(10, 132, 255, 0.1);
}

.progress-steps {
  display: flex;
  align-items: center;
}

.progress-step {
  display: flex;
  align-items: center;
  gap: 6px;
  flex: 1;
  position: relative;
}

.progress-step:not(:last-child)::after {
  content: '';
  flex: 1;
  height: 2px;
  margin: 0 8px;
  background: rgba(15, 23, 42, 0.12);
  border-radius: 1px;
}

html.dark .progress-step:not(:last-child)::after {
  background: rgba(255, 255, 255, 0.15);
}

.progress-step.done:not(:last-child)::after,
.progress-step.active:not(:last-child)::after {
  background: #0a84ff;
}

.step-dot {
  width: 10px;
  height: 10px;
  border-radius: 50%;
  background: rgba(15, 23, 42, 0.2);
  flex-shrink: 0;
}

html.dark .step-dot {
  background: rgba(255, 255, 255, 0.25);
}

.progress-step.active .step-dot {
  background: #0a84ff;
  box-shadow: 0 0 0 0 rgba(10, 132, 255, 0.5);
  animation: step-pulse 1.4s ease-out infinite;
}

.progress-step.done .step-dot {
  background: #22c55e;
}

@keyframes step-pulse {
  0% { box-shadow: 0 0 0 0 rgba(10, 132, 255, 0.5); }
  70% { box-shadow: 0 0 0 7px rgba(10, 132, 255, 0); }
  100% { box-shadow: 0 0 0 0 rgba(10, 132, 255, 0); }
}

.step-label {
  font-size: 12px;
  color: var(--mac-text, #374151);
  opacity: 0.55;
  white-space: nowrap;
}

.progress-step.active .step-label {
  opacity: 1;
  font-weight: 600;
  color: #0a84ff;
}

.progress-step.done .step-label {
  opacity: 0.8;
}

.progress-detail {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 10px;
}

.progress-detail-text {
  font-size: 12.5px;
  line-height: 1.5;
  color: var(--mac-text, #374151);
  animation: progress-fade-in 0.3s ease;
}

@keyframes progress-fade-in {
  from { opacity: 0; transform: translateY(3px); }
  to { opacity: 1; transform: translateY(0); }
}

.progress-elapsed {
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  opacity: 0.55;
  flex-shrink: 0;
}

/* ===== 模型实时生成内容小窗 ===== */
.stream-box {
  margin-top: 2px;
  max-height: 96px;
  overflow-y: auto;
  padding: 8px 10px;
  border-radius: 7px;
  background: rgba(15, 23, 42, 0.05);
  border: 1px solid rgba(15, 23, 42, 0.08);
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 11.5px;
  line-height: 1.55;
  color: var(--mac-text, #374151);
  word-break: break-word;
  white-space: pre-wrap;
}

html.dark .stream-box {
  background: rgba(0, 0, 0, 0.25);
  border-color: rgba(255, 255, 255, 0.1);
}

.stream-text {
  opacity: 0.85;
}

.stream-placeholder {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  opacity: 0.55;
  font-family: inherit;
}

.stream-pulse-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: #0a84ff;
  animation: stream-blink 1.1s ease-in-out infinite;
}

@keyframes stream-blink {
  0%, 100% { opacity: 0.25; }
  50% { opacity: 1; }
}

/* ===== 检测结果 ===== */
.modeltrace-result {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.modeltrace-verdict {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 12px 14px;
  border-radius: 10px;
}

.verdict-match {
  background: rgba(34, 197, 94, 0.12);
  border: 1px solid rgba(34, 197, 94, 0.35);
}

.verdict-mismatch {
  background: rgba(245, 158, 11, 0.12);
  border: 1px solid rgba(245, 158, 11, 0.4);
}

.verdict-error {
  background: rgba(239, 68, 68, 0.12);
  border: 1px solid rgba(239, 68, 68, 0.35);
}

.verdict-icon {
  font-size: 18px;
  font-weight: 700;
  line-height: 1.2;
}

.verdict-match .verdict-icon { color: #16a34a; }
.verdict-mismatch .verdict-icon { color: #d97706; }
.verdict-error .verdict-icon { color: #dc2626; }

.verdict-title {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
}

.verdict-detail {
  margin: 2px 0 0;
  font-size: 12.5px;
  opacity: 0.85;
  word-break: break-word;
}

.modeltrace-bars {
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.modeltrace-bar-row {
  display: grid;
  grid-template-columns: min(40%, 175px) 1fr 56px;
  align-items: center;
  gap: 10px;
  font-size: 12px;
}

.bar-model {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.modeltrace-bar-row.is-top .bar-model {
  font-weight: 600;
}

.modeltrace-bar-row.is-expected .bar-model::after {
  content: ' ★';
  color: #0a84ff;
}

.bar-track {
  height: 8px;
  border-radius: 999px;
  background: rgba(15, 23, 42, 0.08);
  overflow: hidden;
}

html.dark .bar-track {
  background: rgba(255, 255, 255, 0.12);
}

.bar-fill {
  height: 100%;
  border-radius: 999px;
  transition: width 0.25s ease;
}

.fill-top {
  background: #0a84ff;
}

.fill-normal {
  background: rgba(100, 116, 139, 0.55);
}

.bar-value {
  text-align: right;
  font-variant-numeric: tabular-nums;
  opacity: 0.85;
}

.modeltrace-meta {
  display: flex;
  gap: 16px;
  font-size: 11.5px;
  opacity: 0.65;
}

.btn-spinner {
  display: inline-block;
  width: 12px;
  height: 12px;
  margin-right: 6px;
  border: 2px solid currentColor;
  border-right-color: transparent;
  border-radius: 50%;
  animation: spin 0.7s linear infinite;
}

@keyframes spin {
  to { transform: rotate(360deg); }
}
</style>
