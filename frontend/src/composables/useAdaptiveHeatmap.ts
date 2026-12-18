import { ref, computed, type Ref } from 'vue'
import {
  BUCKETS_PER_DAY,
  buildUsageHeatmapMatrix,
  generateFallbackUsageHeatmap,
  type UsageHeatmapWeek,
} from '../data/usageHeatmap'
import { fetchHeatmapStats } from '../services/logs'

const MIN_COLUMNS = 9   // 3 days (3 × 3)
const MAX_DAYS = 21     // 21 days max
const MAX_COLUMNS = MAX_DAYS * BUCKETS_PER_DAY // 63 columns

function readCssCellMetrics(): { cell: number; gap: number } {
  if (typeof window === 'undefined') {
    return { cell: 11, gap: 3 }
  }
  const styles = getComputedStyle(document.documentElement)
  const cell = Number.parseFloat(styles.getPropertyValue('--heatmap-cell')) || (window.innerWidth <= 640 ? 9 : 11)
  const gap = Number.parseFloat(styles.getPropertyValue('--heatmap-gap')) || (window.innerWidth <= 640 ? 2 : 3)
  return { cell, gap }
}

/**
 * 零闪烁定高自适应热力图 Composable
 * 直接监听无 padding 的 .contrib-grid 容器，首帧即满列占位，数据返回仅异步填色。
 */
export function useAdaptiveHeatmap(gridContainerRef: Ref<HTMLElement | null>) {
  const containerWidth = ref(0)
  const visibleColumns = ref(MAX_COLUMNS)
  // 首帧即预置完整 21 天（63 列）空矩阵，彻底消除 42 -> 60 列撑大跳变
  const heatmapData = ref<UsageHeatmapWeek[]>(generateFallbackUsageHeatmap(MAX_DAYS))
  const isLoading = ref(false)
  const hasLoaded = ref(false)

  let resizeObserver: ResizeObserver | null = null
  let inflightPromise: Promise<void> | null = null
  let requestSeq = 0

  const calculateColumns = (width: number): number => {
    if (width <= 0) return MAX_COLUMNS
    const { cell, gap } = readCssCellMetrics()
    const cols = Math.floor((width + gap) / (cell + gap))
    const bounded = Math.max(MIN_COLUMNS, Math.min(MAX_COLUMNS, cols))
    return Math.max(MIN_COLUMNS, Math.floor(bounded / BUCKETS_PER_DAY) * BUCKETS_PER_DAY)
  }

  const syncWidth = (width: number) => {
    if (width <= 0) return
    containerWidth.value = width
    const nextCols = calculateColumns(width)
    if (nextCols !== visibleColumns.value) {
      visibleColumns.value = nextCols
    }
  }

  const loadHeatmapData = async (force = false) => {
    if (hasLoaded.value && !force) return
    if (inflightPromise && !force) return inflightPromise

    const seq = ++requestSeq
    isLoading.value = true
    const task = (async () => {
      try {
        const stats = await fetchHeatmapStats(MAX_DAYS)
        if (seq === requestSeq) {
          heatmapData.value = buildUsageHeatmapMatrix(stats, MAX_DAYS)
          hasLoaded.value = true
        }
      } catch (error) {
        console.error('Failed to load heatmap data:', error)
      } finally {
        if (seq === requestSeq) {
          isLoading.value = false
          inflightPromise = null
        }
      }
    })()

    inflightPromise = task
    return task
  }

  const displayData = computed(() => {
    const data = heatmapData.value
    const count = visibleColumns.value
    if (data.length <= count) return data
    return data.slice(data.length - count)
  })

  const visibleDays = computed(() => Math.max(3, Math.round(visibleColumns.value / BUCKETS_PER_DAY)))

  const observeGrid = () => {
    const el = gridContainerRef.value
    if (!el) return
    cleanupObserver()
    syncWidth(el.getBoundingClientRect().width || el.clientWidth)
    resizeObserver = new ResizeObserver((entries) => {
      for (const entry of entries) {
        syncWidth(entry.contentRect.width)
      }
    })
    resizeObserver.observe(el)
  }

  const cleanupObserver = () => {
    if (resizeObserver) {
      resizeObserver.disconnect()
      resizeObserver = null
    }
  }

  const init = async () => {
    observeGrid()
    await loadHeatmapData(false)
  }

  const reload = async () => {
    observeGrid()
    await loadHeatmapData(true)
  }

  return {
    containerWidth,
    visibleColumns,
    visibleDays,
    displayData,
    isLoading,
    observeGrid,
    init,
    cleanup: cleanupObserver,
    reload,
  }
}
