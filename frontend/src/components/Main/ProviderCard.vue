<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref } from 'vue'
import ProviderInfoPanel from './ProviderInfoPanel.vue'
import type { ProviderInfoRef } from '../../services/providerInfo'
import { useI18n } from 'vue-i18n'
import type { AutomationCard } from '../../data/cards'
import lobeIcons from '../../icons/lobeIconMap'

export type ProviderTab = 'claude' | 'codex' | 'gpt-image' | 'gemini' | 'others'

export interface BlacklistStatus {
  isBlacklisted: boolean
  blacklistLevel: number
  remainingSeconds: number
}

export interface ProviderStatDisplay {
  state: 'loading' | 'ready' | 'empty'
  message?: string
  successRateLabel?: string
  successRateClass?: string
  requests?: string
  tokens?: string
  cost?: string
}

const props = defineProps<{
  infoRef: ProviderInfoRef
  infoRevision: number
  card: AutomationCard
  activeTab: ProviderTab
  activeProxyState?: boolean
  isLastUsed: boolean
  isHighlighted: boolean
  isDirectApplied?: boolean
  isDragging: boolean
  blacklistStatus: BlacklistStatus | null
  stats: ProviderStatDisplay
  resolvedTheme: 'light' | 'dark'
  connectivityIndicatorClass: string
  connectivityTooltip: string
  showModelTraceButton: boolean
  showPelicanTestButton?: boolean
  supportsDedicatedKey: boolean
  dedicatedKey: string
}>()

const emit = defineEmits<{
  (e: 'dragstart', id: number, event: DragEvent): void
  (e: 'dragend'): void
  (e: 'drop', id: number): void
  (e: 'toggle-enabled', card: AutomationCard): void
  (e: 'direct-apply', card: AutomationCard): void
  (e: 'open-model-trace', card: AutomationCard): void
  (e: 'open-pelican-test', card: AutomationCard): void
  (e: 'configure', card: AutomationCard): void
  (e: 'duplicate', card: AutomationCard): void
  (e: 'copy-dedicated-key', card: AutomationCard): void
  (e: 'remove', card: AutomationCard): void
  (e: 'unblock', name: string): void
  (e: 'reset-level', name: string): void
  (e: 'open-official-site', url: string): void
  (e: 'view-logs', card: AutomationCard): void
}>()

const { t, locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))

// Drag-by-handle protection
const dragArmed = ref(false)
const armDrag = () => {
  dragArmed.value = true
}
const disarmDrag = () => {
  dragArmed.value = false
}
const onCardDragStart = (event: DragEvent) => {
  if (!dragArmed.value) {
    event.preventDefault()
    return
  }
  emit('dragstart', props.card.id, event)
}
const onCardDragEnd = () => {
  dragArmed.value = false
  emit('dragend')
}

// More menu (Teleported so never clipped)
const menuOpen = ref(false)
const menuTriggerRef = ref<HTMLButtonElement | null>(null)
const menuPanelRef = ref<HTMLDivElement | null>(null)
const menuPos = ref({ top: 0, left: 0 })

const updateMenuPos = () => {
  const btn = menuTriggerRef.value
  if (!btn) return
  const rect = btn.getBoundingClientRect()
  const panelW = menuPanelRef.value?.offsetWidth || 180
  const panelH = menuPanelRef.value?.offsetHeight || 220
  let left = rect.right - panelW
  left = Math.max(10, Math.min(left, window.innerWidth - panelW - 10))
  let top = rect.bottom + 6
  if (top + panelH > window.innerHeight - 10 && rect.top - panelH - 6 > 10) {
    top = rect.top - panelH - 6
  }
  menuPos.value = { top, left }
}

const toggleMenu = async () => {
  menuOpen.value = !menuOpen.value
  if (menuOpen.value) {
    await nextTick()
    updateMenuPos()
  }
}

const closeMenu = () => {
  menuOpen.value = false
}

const runMenuAction = (fn: () => void) => {
  closeMenu()
  fn()
}

const handleOutsidePointer = (event: MouseEvent) => {
  if (!menuOpen.value) return
  const target = event.target as Node | null
  if (target && (menuTriggerRef.value?.contains(target) || menuPanelRef.value?.contains(target))) {
    return
  }
  closeMenu()
}

const handleEscape = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && menuOpen.value) {
    closeMenu()
  }
}

if (typeof window !== 'undefined') {
  window.addEventListener('pointerdown', handleOutsidePointer, true)
  window.addEventListener('keydown', handleEscape)
}

onBeforeUnmount(() => {
  if (typeof window !== 'undefined') {
    window.removeEventListener('pointerdown', handleOutsidePointer, true)
    window.removeEventListener('keydown', handleEscape)
  }
})

const hasUpstreamInfo = computed(() =>
  ['sub2api', 'newapi', 'cliproxyapi', 'deepseek'].includes(props.card.upstreamInfo?.type || ''),
)

const concurrencyBadgeTooltip = computed(() => {
  const limit = props.card.maxConcurrency || 0
  if (limit <= 0) return ''
  const mode = props.card.concurrencyOverflow || 'wait'
  const waitSec =
    props.card.concurrencyWaitSeconds && props.card.concurrencyWaitSeconds > 0
      ? props.card.concurrencyWaitSeconds
      : mode === 'wait_failover'
        ? 15
        : 60
  let strategyText = t('components.main.concurrency.waitTooltip', { seconds: waitSec })
  if (mode === 'wait_failover') {
    strategyText = t('components.main.concurrency.waitFailoverTooltip', { seconds: waitSec })
  } else if (mode === 'failover') {
    strategyText = t('components.main.concurrency.failoverTooltip')
  }
  const group = (props.card.concurrencyGroup || '').trim()
  const groupSuffix = group ? ` · ${t('components.main.concurrency.groupSuffix', { group })}` : ''
  return `${t('components.main.concurrency.limitPrefix', { limit })} · ${strategyText}${groupSuffix}`
})

const iconSvg = (name: string) => {
  if (!name) return ''
  return lobeIcons[name.toLowerCase()] ?? ''
}

const vendorInitials = (name: string) => {
  if (!name) return 'AI'
  return name
    .split(/\s+/)
    .filter(Boolean)
    .map((word) => word[0])
    .join('')
    .slice(0, 2)
    .toUpperCase()
}

const formatOfficialSite = (site: string) => {
  if (!site) return ''
  try {
    const target = site.startsWith('http://') || site.startsWith('https://') ? site : `https://${site}`
    const url = new URL(target)
    return url.hostname.replace(/^www\./, '')
  } catch {
    return site
  }
}

const formatBlacklistCountdown = (remainingSeconds: number): string => {
  const minutes = Math.floor(remainingSeconds / 60)
  const seconds = remainingSeconds % 60
  return `${minutes}${t('components.main.blacklist.minutes')}${seconds}${t('components.main.blacklist.seconds')}`
}

const showBlBadge = computed(() => {
  return props.blacklistStatus && props.blacklistStatus.blacklistLevel > 0
})
</script>

<template>
  <article
    :class="[
      'automation-card',
      { 'has-upstream-info': hasUpstreamInfo },
      { 'is-disabled': !card.enabled },
      { dragging: isDragging },
      { 'is-last-used': isLastUsed },
      { 'is-highlighted': isHighlighted },
    ]"
    :draggable="dragArmed"
    @dragstart="onCardDragStart"
    @dragend="onCardDragEnd"
    @drop="emit('drop', card.id)"
  >
    <div class="card-leading">
      <!-- Drag Handle (only handle initiates drag, preventing accidental drags on text selection) -->
      <span
        class="drag-handle"
        :title="isZh ? '拖拽调整同级顺序' : 'Drag to reorder'"
        @mousedown="armDrag"
        @mouseup="disarmDrag"
        @mouseleave="disarmDrag"
      >
        ⋮⋮
      </span>

      <div class="card-icon" :style="{ backgroundColor: card.tint, color: card.accent }">
        <span v-if="!iconSvg(card.icon)" class="icon-fallback">
          {{ vendorInitials(card.name) }}
        </span>
        <span v-else class="icon-svg" v-html="iconSvg(card.icon)" aria-hidden="true"></span>
      </div>

      <div class="card-text">
        <!-- Line 1: Name + Status Badges -->
        <div class="card-title-row">
          <p class="card-title">{{ card.name }}</p>

          <span v-if="card.level" class="level-badge scheduling-level" :class="`level-${card.level}`">
            L{{ card.level }}
          </span>

          <span
            v-if="card.availabilityMonitorEnabled"
            class="connectivity-dot"
            :class="connectivityIndicatorClass"
            :title="connectivityTooltip"
          ></span>

          <span
            v-if="showBlBadge"
            :class="['blacklist-level-badge', `bl-level-${blacklistStatus!.blacklistLevel}`]"
            :title="t('components.main.blacklist.levelTitle', { level: blacklistStatus!.blacklistLevel })"
          >
            BL{{ blacklistStatus!.blacklistLevel }}
          </span>

          <span
            v-if="card.neverBlacklist"
            class="never-blacklist-badge"
            :title="t('components.main.blacklist.neverBlacklistHint')"
          >
            🛡️
          </span>

          <span
            v-if="card.maxConcurrency && card.maxConcurrency > 0"
            class="concurrency-limit-badge"
            :title="concurrencyBadgeTooltip"
          >
            {{ t('components.main.concurrency.badge', { limit: card.maxConcurrency }) }}
          </span>

          <span v-if="isLastUsed" class="last-used-inline">
            ✓ {{ isZh ? '最近使用' : t('components.main.providers.lastUsed') }}
          </span>
        </div>

        <!-- Line 2: Compact Tabular Metrics + Inline Upstream Summary -->
        <div class="card-metrics-row">
          <p class="card-metrics">
            <template v-if="stats.state !== 'ready'">
              {{ stats.message }}
            </template>
            <template v-else>
              <span
                v-if="stats.successRateLabel"
                class="card-success-rate"
                :class="stats.successRateClass"
              >
                {{ stats.successRateLabel }}
              </span>
              <span class="card-metric-separator" aria-hidden="true">·</span>
              <span>{{ stats.requests }}</span>
              <span class="card-metric-separator" aria-hidden="true">·</span>
              <span>{{ stats.tokens }}</span>
              <span class="card-metric-separator" aria-hidden="true">·</span>
              <span>{{ stats.cost }}</span>
            </template>
          </p>

          <template v-if="hasUpstreamInfo">
            <span class="card-metric-separator" aria-hidden="true">·</span>
            <ProviderInfoPanel
              :card="card"
              :provider-ref="infoRef"
              :revision="infoRevision"
              :theme="resolvedTheme"
            />
          </template>

          <!-- Compact Degraded Level Reset Strip -->
          <span
            v-if="!blacklistStatus?.isBlacklisted && blacklistStatus && blacklistStatus.blacklistLevel > 0"
            class="degraded-inline-tag"
          >
            · {{ t('components.main.blacklist.levelHint') }}
            <button
              class="reset-level-mini"
              type="button"
              :title="t('components.main.blacklist.resetLevelHint')"
              @click.stop="emit('reset-level', card.name)"
            >
              ✕
            </button>
          </span>
        </div>

        <!-- Compact Single-Row Blacklist Strip (only when blocked) -->
        <div v-if="blacklistStatus?.isBlacklisted" class="blacklist-strip">
          <span class="blacklist-strip-text">
            ⛔ {{ t('components.main.blacklist.blocked') }} ·
            {{ t('components.main.blacklist.remaining') }} {{ formatBlacklistCountdown(blacklistStatus.remainingSeconds) }}
          </span>
          <div class="blacklist-strip-actions">
            <button
              class="unblock-mini primary"
              type="button"
              :title="t('components.main.blacklist.unblockAndResetHint')"
              @click.stop="emit('unblock', card.name)"
            >
              {{ t('components.main.blacklist.unblockAndReset') }}
            </button>
            <button
              class="unblock-mini"
              type="button"
              :title="t('components.main.blacklist.resetLevelHint')"
              @click.stop="emit('reset-level', card.name)"
            >
              {{ t('components.main.blacklist.resetLevel') }}
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- Clean Right Action Cluster: Max 4 controls [Switch] [Edit] [Key (if exists)] [⋯ More] -->
    <div class="card-actions">
      <label class="mac-switch sm" :title="t('components.main.form.labels.enabled')">
        <input type="checkbox" v-model="card.enabled" @change="emit('toggle-enabled', card)" />
        <span></span>
      </label>

      <button
        type="button"
        class="ghost-icon"
        :data-tooltip="t('components.main.form.editTitle')"
        @click="emit('configure', card)"
      >
        <svg viewBox="0 0 24 24" aria-hidden="true">
          <path
            d="M11.983 2.25a1.125 1.125 0 0 1 1.077.81l.563 2.101a7.482 7.482 0 0 1 2.326 1.343l2.08-.621a1.125 1.125 0 0 1 1.356.651l1.313 3.207a1.125 1.125 0 0 1-.442 1.339l-1.86 1.205a7.418 7.418 0 0 1 0 2.686l1.86 1.205a1.125 1.125 0 0 1 .442 1.339l-1.313 3.207a1.125 1.125 0 0 1-1.356.651l-2.08-.621a7.482 7.482 0 0 1-2.326 1.343l-.563 2.101a1.125 1.125 0 0 1-1.077.81h-2.634a1.125 1.125 0 0 1-1.077-.81l-.563-2.101a7.482 7.482 0 0 1-2.326-1.343l-2.08.621a1.125 1.125 0 0 1-1.356-.651l-1.313-3.207a1.125 1.125 0 0 1 .442-1.339l1.86-1.205a7.418 7.418 0 0 1 0-2.686l-1.86-1.205a1.125 1.125 0 0 1-.442-1.339l1.313-3.207a1.125 1.125 0 0 1 1.356-.651l2.08.621a7.482 7.482 0 0 1 2.326-1.343l.563-2.101a1.125 1.125 0 0 1 1.077-.81h2.634z"
            fill="none"
            stroke="currentColor"
            stroke-width="1.6"
            stroke-linecap="round"
            stroke-linejoin="round"
          />
          <path d="M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0z" fill="none" stroke="currentColor" stroke-width="1.6" />
        </svg>
      </button>

      <!-- Show 1-click Copy Key button directly ONLY when a dedicated key already exists -->
      <button
        v-if="supportsDedicatedKey && dedicatedKey"
        type="button"
        class="ghost-icon has-dedicated-key"
        :data-tooltip="t('components.main.dedicatedKey.copy', { masked: dedicatedKey })"
        @click.stop="emit('copy-dedicated-key', card)"
      >
        <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
          <circle cx="8" cy="15" r="4" />
          <path d="M10.85 12.15 19 4m-3 3 2 2m-4-1 2 2" />
        </svg>
      </button>

      <!-- More Actions Dropdown Button -->
      <button
        ref="menuTriggerRef"
        type="button"
        class="ghost-icon"
        :aria-expanded="menuOpen"
        :title="isZh ? '更多操作' : 'More actions'"
        @click.stop="toggleMenu"
      >
        <svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
          <circle cx="5.5" cy="12" r="1.75" />
          <circle cx="12" cy="12" r="1.75" />
          <circle cx="18.5" cy="12" r="1.75" />
        </svg>
      </button>

      <Teleport to="body">
        <div
          v-if="menuOpen"
          ref="menuPanelRef"
          class="card-more-menu"
          role="menu"
          :style="{ top: `${menuPos.top}px`, left: `${menuPos.left}px` }"
        >
          <button
            v-if="supportsDedicatedKey"
            type="button"
            class="menu-item"
            role="menuitem"
            @click="runMenuAction(() => emit('copy-dedicated-key', card))"
          >
            <span>🔑</span>
            <span>{{ dedicatedKey ? (isZh ? '复制专属 Key' : 'Copy Dedicated Key') : t('components.main.dedicatedKey.create') }}</span>
          </button>

          <button
            v-if="showModelTraceButton"
            type="button"
            class="menu-item"
            role="menuitem"
            @click="runMenuAction(() => emit('open-model-trace', card))"
          >
            <span>🛡️</span>
            <span>{{ t('components.main.modelTrace.tooltip') }}</span>
          </button>

          <button
            v-if="showPelicanTestButton ?? showModelTraceButton"
            type="button"
            class="menu-item"
            role="menuitem"
            @click="runMenuAction(() => emit('open-pelican-test', card))"
          >
            <span>🚲</span>
            <span>{{ t('components.main.pelicanTest.title') }}</span>
          </button>

          <button
            type="button"
            class="menu-item"
            role="menuitem"
            @click="runMenuAction(() => emit('view-logs', card))"
          >
            <span>📊</span>
            <span>{{ isZh ? '查看该渠道日志' : 'View Provider Logs' }}</span>
          </button>

          <button
            v-if="card.officialSite"
            type="button"
            class="menu-item"
            role="menuitem"
            @click="runMenuAction(() => emit('open-official-site', card.officialSite))"
          >
            <span>🌐</span>
            <span class="truncate">{{ formatOfficialSite(card.officialSite) }}</span>
          </button>

          <div class="menu-divider"></div>

          <button
            type="button"
            class="menu-item"
            role="menuitem"
            @click="runMenuAction(() => emit('duplicate', card))"
          >
            <span>📋</span>
            <span>{{ t('components.main.controls.duplicate') }}</span>
          </button>

          <button
            type="button"
            class="menu-item danger"
            role="menuitem"
            @click="runMenuAction(() => emit('remove', card))"
          >
            <span>🗑️</span>
            <span>{{ t('components.main.form.actions.delete') }}</span>
          </button>
        </div>
      </Teleport>
    </div>
  </article>
</template>

<style scoped>
.automation-card.is-disabled {
  opacity: 0.68;
}

.automation-card.is-last-used {
  border-color: rgba(16, 185, 129, 0.55);
}

html.dark .automation-card.is-last-used {
  border-color: rgba(52, 211, 153, 0.45);
}

.automation-card.is-highlighted {
  animation: highlight-pulse 0.6s ease-in-out 2;
  border-color: rgb(245, 158, 11);
}

@keyframes highlight-pulse {
  0%, 100% { box-shadow: 0 0 0 1px rgba(245, 158, 11, 0.25); }
  50% { box-shadow: 0 0 12px rgba(245, 158, 11, 0.55); }
}

.drag-handle {
  color: var(--mac-text-secondary);
  opacity: 0.45;
  font-size: 12px;
  line-height: 1;
  letter-spacing: -1px;
  cursor: grab;
  user-select: none;
  padding: 4px 2px;
  flex-shrink: 0;
  transition: opacity 0.15s ease, color 0.15s ease;
}

.drag-handle:hover {
  opacity: 0.95;
  color: var(--mac-text);
}

.drag-handle:active {
  cursor: grabbing;
}

.card-text {
  flex: 1;
  min-width: 0;
  text-align: left;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.card-title-row {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.card-title {
  margin: 0;
  font-size: 13.5px;
  font-weight: 600;
  color: var(--mac-text);
  line-height: 1.3;
}

/* Fixed Connectivity Dot (moved into ProviderCard scoped CSS) */
.connectivity-dot {
  display: inline-block;
  width: 7.5px;
  height: 7.5px;
  border-radius: 50%;
  flex-shrink: 0;
}

.connectivity-green {
  background: #10b981;
  box-shadow: 0 0 0 2px rgba(16, 185, 129, 0.2);
}

.connectivity-yellow {
  background: #f59e0b;
  box-shadow: 0 0 0 2px rgba(245, 158, 11, 0.2);
}

.connectivity-red {
  background: #ef4444;
  box-shadow: 0 0 0 2px rgba(239, 68, 68, 0.2);
}

.connectivity-gray {
  background: #94a3b8;
}

.level-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 24px;
  height: 18px;
  padding: 0 5px;
  border-radius: 5px;
  font-family: var(--font-mono);
  font-size: 11px;
  font-weight: 700;
  line-height: 1;
}

.blacklist-level-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 18px;
  padding: 0 6px;
  border-radius: 5px;
  font-family: var(--font-mono);
  font-size: 11px;
  font-weight: 700;
  background: rgba(239, 68, 68, 0.14);
  color: #dc2626;
}

html.dark .blacklist-level-badge {
  background: rgba(239, 68, 68, 0.22);
  color: #f87171;
}

.never-blacklist-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 18px;
  padding: 0 4px;
  border-radius: 5px;
  font-size: 11px;
  background: rgba(59, 130, 246, 0.12);
}

.concurrency-limit-badge {
  display: inline-flex;
  align-items: center;
  height: 18px;
  padding: 0 6px;
  border-radius: 5px;
  font-size: 11px;
  font-weight: 600;
  background: rgba(99, 102, 241, 0.12);
  color: rgb(79, 70, 229);
  white-space: nowrap;
}

html.dark .concurrency-limit-badge {
  background: rgba(99, 102, 241, 0.22);
  color: rgb(165, 180, 252);
}

.last-used-inline {
  display: inline-flex;
  align-items: center;
  height: 18px;
  padding: 0 6px;
  border-radius: 5px;
  font-size: 11px;
  font-weight: 600;
  background: rgba(16, 185, 129, 0.12);
  color: #059669;
}

html.dark .last-used-inline {
  background: rgba(52, 211, 153, 0.16);
  color: #34d399;
}

.card-metrics-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 2px;
  min-width: 0;
}

.card-metrics {
  margin: 0;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--mac-text-secondary);
  font-variant-numeric: tabular-nums;
}

.card-metric-separator {
  display: inline-block;
  padding: 0 4px;
  color: var(--mac-text-secondary);
  opacity: 0.5;
}

.degraded-inline-tag {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 11.5px;
  color: #d97706;
}

html.dark .degraded-inline-tag {
  color: #fbbf24;
}

.reset-level-mini {
  border: none;
  background: transparent;
  color: inherit;
  cursor: pointer;
  padding: 0 2px;
  font-size: 11px;
}

.blacklist-strip {
  margin-top: 4px;
  padding: 4px 8px;
  border-radius: 6px;
  background: rgba(239, 68, 68, 0.1);
  border: 1px solid rgba(239, 68, 68, 0.26);
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 12px;
  color: #dc2626;
}

html.dark .blacklist-strip {
  background: rgba(239, 68, 68, 0.16);
  color: #fca5a5;
}

.blacklist-strip-text {
  font-weight: 600;
  font-variant-numeric: tabular-nums;
}

.blacklist-strip-actions {
  display: inline-flex;
  gap: 6px;
}

.unblock-mini {
  height: 22px;
  padding: 0 8px;
  border-radius: 5px;
  border: 1px solid var(--mac-border);
  background: var(--mac-surface);
  color: var(--mac-text);
  font-size: 11.5px;
  font-weight: 600;
  cursor: pointer;
}

.unblock-mini.primary {
  border-color: transparent;
  background: #ef4444;
  color: #fff;
}

.ghost-icon.has-dedicated-key {
  color: var(--mac-accent);
  background: color-mix(in srgb, var(--mac-accent) 12%, transparent);
}

/* Teleported More Menu */
.card-more-menu {
  position: fixed;
  z-index: 3500;
  min-width: 176px;
  max-width: 220px;
  padding: 4px;
  border-radius: 9px;
  background: var(--mac-surface);
  border: 1px solid var(--mac-border);
  box-shadow: 0 14px 34px rgba(0, 0, 0, 0.22);
  display: flex;
  flex-direction: column;
  gap: 1px;
}

html.dark .card-more-menu {
  background: #1e222c;
  box-shadow: 0 16px 38px rgba(0, 0, 0, 0.55);
}

.menu-item {
  width: 100%;
  height: 30px;
  padding: 0 9px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--mac-text);
  font-size: 12.5px;
  font-weight: 500;
  display: flex;
  align-items: center;
  gap: 8px;
  text-align: left;
  cursor: pointer;
  box-sizing: border-box;
}

.menu-item:hover {
  background: var(--mac-surface-hover);
}

.menu-item.danger {
  color: #ef4444;
}

.menu-item.danger:hover {
  background: rgba(239, 68, 68, 0.1);
}

.menu-divider {
  height: 1px;
  margin: 3px 4px;
  background: var(--mac-divider);
}

.truncate {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>
