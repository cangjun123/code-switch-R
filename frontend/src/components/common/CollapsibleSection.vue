<script setup lang="ts">
import { computed, ref } from 'vue'

const props = withDefaults(
  defineProps<{
    title: string
    badge?: string
    storageKey?: string
    defaultCollapsed?: boolean
  }>(),
  {
    badge: '',
    storageKey: '',
    defaultCollapsed: true,
  },
)

const STORAGE_PREFIX = 'settings-section-collapsed-'

const readStored = (key: string): boolean | null => {
  if (!key) return null
  const cached = localStorage.getItem(STORAGE_PREFIX + key)
  return cached !== null ? cached === 'true' : null
}

const collapsed = defineModel<boolean>('collapsed', { default: undefined })
const internalCollapsed = ref<boolean>(readStored(props.storageKey) ?? props.defaultCollapsed)

const isCollapsed = computed(() =>
  collapsed.value !== undefined ? collapsed.value : internalCollapsed.value,
)

const emit = defineEmits<{ toggle: [collapsed: boolean] }>()

const toggle = () => {
  const next = !isCollapsed.value
  if (collapsed.value === undefined) {
    internalCollapsed.value = next
    if (props.storageKey) {
      localStorage.setItem(STORAGE_PREFIX + props.storageKey, String(next))
    }
  } else {
    collapsed.value = next
  }
  emit('toggle', next)
}
</script>

<template>
  <section class="collapsible-section" :class="{ collapsed: isCollapsed }">
    <div
      class="mac-section-header"
      role="button"
      tabindex="0"
      :aria-expanded="!isCollapsed"
      @click="toggle"
      @keydown.enter.prevent="toggle"
      @keydown.space.prevent="toggle"
    >
      <div class="section-title-wrap">
        <h2 class="mac-section-title">{{ title }}</h2>
        <span v-if="badge" class="section-badge">{{ badge }}</span>
      </div>
      <span class="section-collapse-indicator" aria-hidden="true">{{ isCollapsed ? '▸' : '▾' }}</span>
    </div>
    <div v-show="!isCollapsed" class="mac-panel collapsible-section-body">
      <slot />
    </div>
  </section>
</template>

<style scoped>
.collapsible-section-body {
  padding: 0;
}

.mac-section-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  cursor: pointer;
  padding: 2px 4px 6px;
}

.section-title-wrap {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.mac-section-header .mac-section-title {
  margin: 0;
  cursor: pointer;
}

.section-badge {
  font-size: 11px;
  font-weight: 500;
  padding: 1px 6px;
  border-radius: 5px;
  background: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
  color: var(--mac-text-secondary);
}

.mac-section-header:focus-visible {
  outline: 2px solid var(--mac-accent);
  outline-offset: 2px;
  border-radius: 6px;
}

.section-collapse-indicator {
  color: var(--mac-text-secondary);
  font-size: 12px;
  user-select: none;
}

section.collapsed .mac-section-header {
  padding-bottom: 2px;
  opacity: 0.85;
}
</style>
