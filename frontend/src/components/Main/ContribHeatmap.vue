<script setup lang="ts">
import { ref, reactive, computed, watch, nextTick, onMounted, onUnmounted, onActivated, onDeactivated } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAdaptiveHeatmap } from '../../composables/useAdaptiveHeatmap'
import type { UsageHeatmapDay } from '../../data/usageHeatmap'

const props = defineProps<{
  visible: boolean
}>()

const { t, locale } = useI18n()

const gridContainerRef = ref<HTMLElement | null>(null)
const tooltipRef = ref<HTMLElement | null>(null)

const {
  displayData: usageHeatmap,
  visibleDays,
  observeGrid,
  init: initHeatmap,
  cleanup: cleanupHeatmap,
  reload: reloadHeatmap,
} = useAdaptiveHeatmap(gridContainerRef)

const intensityClass = (value: number) => `gh-level-${value}`

type TooltipPlacement = 'above' | 'below'

const usageTooltip = reactive({
  visible: false,
  label: '',
  dateKey: '',
  left: 0,
  top: 0,
  placement: 'above' as TooltipPlacement,
  requests: 0,
  inputTokens: 0,
  outputTokens: 0,
  reasoningTokens: 0,
  cost: 0,
})

const windowTotals = computed(() => {
  let requests = 0
  let tokens = 0
  let cost = 0
  for (const col of usageHeatmap.value) {
    for (const cell of col) {
      requests += cell.requests || 0
      tokens += (cell.inputTokens || 0) + (cell.outputTokens || 0) + (cell.reasoningTokens || 0)
      cost += cell.cost || 0
    }
  }
  return { requests, tokens, cost }
})

const formatMetric = (value: number) => value.toLocaleString()

const formatTokenNumber = (value: number) => {
  if (value >= 1_000_000_000) return `${(value / 1_000_000_000).toFixed(2)}B`
  if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(2)}M`
  if (value >= 1_000) return `${(value / 1_000).toFixed(1)}k`
  return value.toLocaleString()
}

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))

const tooltipDateFormatter = computed(() =>
  new Intl.DateTimeFormat(locale.value || 'en', {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  }),
)

const currencyFormatter = computed(() =>
  new Intl.NumberFormat(locale.value || 'en', {
    style: 'currency',
    currency: 'USD',
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  }),
)

const formattedTooltipLabel = computed(() => {
  if (!usageTooltip.dateKey) return usageTooltip.label
  const date = new Date(usageTooltip.dateKey)
  if (Number.isNaN(date.getTime())) return usageTooltip.label
  return tooltipDateFormatter.value.format(date)
})

const formattedTooltipAmount = computed(() =>
  currencyFormatter.value.format(Math.max(usageTooltip.cost, 0)),
)

const usageTooltipMetrics = computed(() => [
  {
    key: 'cost',
    label: t('components.main.heatmap.metrics.cost'),
    value: formattedTooltipAmount.value,
  },
  {
    key: 'requests',
    label: t('components.main.heatmap.metrics.requests'),
    value: formatMetric(usageTooltip.requests),
  },
  {
    key: 'inputTokens',
    label: t('components.main.heatmap.metrics.inputTokens'),
    value: formatTokenNumber(usageTooltip.inputTokens),
  },
  {
    key: 'outputTokens',
    label: t('components.main.heatmap.metrics.outputTokens'),
    value: formatTokenNumber(usageTooltip.outputTokens),
  },
  {
    key: 'reasoningTokens',
    label: t('components.main.heatmap.metrics.reasoningTokens'),
    value: formatTokenNumber(usageTooltip.reasoningTokens),
  },
])

const clamp = (value: number, min: number, max: number) => {
  if (max <= min) return min
  return Math.min(Math.max(value, min), max)
}

const showUsageTooltip = (day: UsageHeatmapDay, event: MouseEvent) => {
  const target = event.currentTarget as HTMLElement | null
  const cellRect = target?.getBoundingClientRect()
  if (!cellRect) return
  usageTooltip.label = day.label
  usageTooltip.dateKey = day.dateKey
  usageTooltip.requests = day.requests
  usageTooltip.inputTokens = day.inputTokens
  usageTooltip.outputTokens = day.outputTokens
  usageTooltip.reasoningTokens = day.reasoningTokens
  usageTooltip.cost = day.cost

  const rect = tooltipRef.value?.getBoundingClientRect()
  const tooltipWidth = rect?.width ?? 200
  const tooltipHeight = rect?.height ?? 116
  const viewportWidth = window.innerWidth
  const viewportHeight = window.innerHeight
  const centerX = cellRect.left + cellRect.width / 2
  const halfWidth = tooltipWidth / 2
  usageTooltip.left = clamp(centerX, 16 + halfWidth, Math.max(16 + halfWidth, viewportWidth - halfWidth - 16))

  const canShowAbove = cellRect.top - tooltipHeight - 10 >= 16
  usageTooltip.placement = canShowAbove ? 'above' : 'below'
  const desiredTop = canShowAbove ? cellRect.top - tooltipHeight - 10 : cellRect.bottom + 10
  usageTooltip.top = clamp(desiredTop, 16, Math.max(16, viewportHeight - tooltipHeight - 16))
  usageTooltip.visible = true
}

const hideUsageTooltip = () => {
  usageTooltip.visible = false
}

watch(
  () => props.visible,
  async (vis) => {
    if (vis) {
      await nextTick()
      void initHeatmap()
    } else {
      hideUsageTooltip()
      cleanupHeatmap()
    }
  },
)

let mountedReady = false
onMounted(() => {
  mountedReady = true
  if (props.visible) {
    void initHeatmap()
  }
})

onActivated(() => {
  if (!mountedReady) return
  if (props.visible) {
    observeGrid()
  }
})

onDeactivated(() => {
  hideUsageTooltip()
  cleanupHeatmap()
})

onUnmounted(() => {
  cleanupHeatmap()
})

defineExpose({
  reload: reloadHeatmap,
})
</script>

<template>
  <section
    v-if="visible"
    class="contrib-wall"
    :aria-label="t('components.main.heatmap.ariaLabel')"
  >
    <div class="contrib-legend">
      <div class="heatmap-summary">
        <span class="heatmap-title">{{ isZh ? `请求热力图 (${visibleDays}天)` : `Activity (${visibleDays}d)` }}</span>
        <span class="summary-sep">·</span>
        <span class="summary-item">
          {{ isZh ? '请求' : 'Reqs' }} <strong>{{ formatMetric(windowTotals.requests) }}</strong>
        </span>
        <span class="summary-sep">·</span>
        <span class="summary-item">
          Tokens <strong>{{ formatTokenNumber(windowTotals.tokens) }}</strong>
        </span>
        <span class="summary-sep">·</span>
        <span class="summary-item">
          {{ isZh ? '消耗' : 'Cost' }} <strong>{{ currencyFormatter.format(windowTotals.cost) }}</strong>
        </span>
      </div>
      <div class="legend-scale">
        <span>{{ t('components.main.heatmap.legendLow') }}</span>
        <span v-for="level in 5" :key="level" :class="['legend-box', intensityClass(level - 1)]" />
        <span>{{ t('components.main.heatmap.legendHigh') }}</span>
      </div>
    </div>

    <div ref="gridContainerRef" class="contrib-grid">
      <div
        v-for="(week, weekIndex) in usageHeatmap"
        :key="weekIndex"
        class="contrib-column"
      >
        <div
          v-for="(day, dayIndex) in week"
          :key="dayIndex"
          class="contrib-cell"
          :class="intensityClass(day.intensity)"
          @mouseenter="showUsageTooltip(day, $event)"
          @click="showUsageTooltip(day, $event)"
          @mouseleave="hideUsageTooltip"
        />
      </div>
    </div>

    <div
      v-if="usageTooltip.visible"
      ref="tooltipRef"
      class="contrib-tooltip"
      :class="usageTooltip.placement"
      :style="{ left: `${usageTooltip.left}px`, top: `${usageTooltip.top}px` }"
    >
      <p class="tooltip-heading">{{ formattedTooltipLabel }}</p>
      <ul class="tooltip-metrics">
        <li v-for="metric in usageTooltipMetrics" :key="metric.key">
          <span class="metric-label">{{ metric.label }}</span>
          <span class="metric-value">{{ metric.value }}</span>
        </li>
      </ul>
    </div>
  </section>
</template>

<style scoped>
.heatmap-summary {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.heatmap-title {
  font-weight: 600;
  color: var(--mac-text);
}

.summary-sep {
  opacity: 0.45;
}

.summary-item strong {
  font-family: var(--font-mono);
  font-weight: 600;
  color: var(--mac-text);
  margin-left: 2px;
}

.legend-scale {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 11.5px;
}
</style>
