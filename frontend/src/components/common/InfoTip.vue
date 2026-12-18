<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref } from 'vue'

const props = defineProps<{
  text?: string
}>()

const open = ref(false)
const pinned = ref(false)
const triggerRef = ref<HTMLButtonElement | null>(null)
const tipRef = ref<HTMLDivElement | null>(null)
const pos = ref({ top: 0, left: 0 })
let hideTimer: ReturnType<typeof setTimeout> | null = null

const clearHide = () => {
  if (hideTimer) {
    clearTimeout(hideTimer)
    hideTimer = null
  }
}

const updatePosition = () => {
  const trigger = triggerRef.value
  if (!trigger) return
  const rect = trigger.getBoundingClientRect()
  const tipEl = tipRef.value
  const tipW = tipEl?.offsetWidth || 280
  const tipH = tipEl?.offsetHeight || 64
  const margin = 10

  let left = rect.left + rect.width / 2 - tipW / 2
  left = Math.max(margin, Math.min(left, window.innerWidth - tipW - margin))

  let top = rect.top - tipH - 8
  if (top < margin) {
    top = rect.bottom + 8
  }
  pos.value = { top, left }
}

const show = async () => {
  if (!props.text) return
  clearHide()
  open.value = true
  await nextTick()
  updatePosition()
}

const scheduleHide = () => {
  if (pinned.value) return
  clearHide()
  hideTimer = setTimeout(() => {
    open.value = false
  }, 120)
}

const togglePin = async (event: MouseEvent) => {
  event.stopPropagation()
  event.preventDefault()
  if (!props.text) return
  if (pinned.value) {
    pinned.value = false
    open.value = false
    return
  }
  pinned.value = true
  await show()
}

const handleOutside = (event: MouseEvent) => {
  if (!open.value) return
  const target = event.target as Node | null
  if (target && (triggerRef.value?.contains(target) || tipRef.value?.contains(target))) {
    return
  }
  pinned.value = false
  open.value = false
}

const handleKeydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && open.value) {
    pinned.value = false
    open.value = false
  }
}

if (typeof window !== 'undefined') {
  window.addEventListener('pointerdown', handleOutside, true)
  window.addEventListener('keydown', handleKeydown)
}

onBeforeUnmount(() => {
  clearHide()
  if (typeof window !== 'undefined') {
    window.removeEventListener('pointerdown', handleOutside, true)
    window.removeEventListener('keydown', handleKeydown)
  }
})
</script>

<template>
  <span v-if="text" class="info-tip-wrap">
    <button
      ref="triggerRef"
      type="button"
      class="info-tip-btn"
      :aria-expanded="open"
      :aria-label="text"
      @mouseenter="show"
      @mouseleave="scheduleHide"
      @focus="show"
      @blur="scheduleHide"
      @click="togglePin"
    >
      <svg viewBox="0 0 16 16" fill="none" aria-hidden="true">
        <circle cx="8" cy="8" r="6.25" stroke="currentColor" stroke-width="1.3" />
        <path d="M8 7.2v3.6M8 5.1h.01" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" />
      </svg>
    </button>
    <Teleport to="body">
      <div
        v-if="open"
        ref="tipRef"
        role="tooltip"
        class="info-tip-bubble"
        :style="{ top: `${pos.top}px`, left: `${pos.left}px` }"
        @mouseenter="clearHide"
        @mouseleave="scheduleHide"
      >
        {{ text }}
      </div>
    </Teleport>
  </span>
</template>

<style scoped>
.info-tip-wrap {
  display: inline-flex;
  align-items: center;
  vertical-align: middle;
}

.info-tip-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 16px;
  height: 16px;
  padding: 0;
  margin: 0;
  border: none;
  border-radius: 999px;
  background: transparent;
  color: var(--mac-text-secondary);
  opacity: 0.75;
  cursor: help;
  transition: color 0.15s ease, opacity 0.15s ease, background 0.15s ease;
}

.info-tip-btn:hover,
.info-tip-btn:focus-visible {
  color: var(--mac-accent);
  opacity: 1;
  outline: none;
}

.info-tip-btn svg {
  width: 13.5px;
  height: 13.5px;
  display: block;
}

.info-tip-bubble {
  position: fixed;
  z-index: 4000;
  max-width: min(300px, calc(100vw - 24px));
  padding: 7px 10px;
  border-radius: 8px;
  background: rgba(15, 23, 42, 0.96);
  border: 1px solid rgba(255, 255, 255, 0.12);
  box-shadow: 0 12px 28px rgba(0, 0, 0, 0.28);
  color: #f8fafc;
  font-size: 12px;
  font-weight: 400;
  line-height: 1.48;
  white-space: normal;
  word-break: break-word;
  pointer-events: auto;
}
</style>
