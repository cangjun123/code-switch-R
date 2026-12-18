<script setup lang="ts">
import InfoTip from '../common/InfoTip.vue'

defineProps<{
  label: string
  subLabel?: string
  tip?: string
}>()
</script>

<template>
  <div class="mac-list-row">
    <div class="mac-list-text">
      <div class="mac-list-label-row">
        <span class="mac-list-label">{{ label }}</span>
        <InfoTip v-if="tip" :text="tip" />
      </div>
      <div v-if="subLabel" class="mac-list-sublabel">{{ subLabel }}</div>
    </div>
    <div class="mac-list-control">
      <slot />
    </div>
  </div>
</template>

<style scoped>
.mac-list-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  min-height: 42px;
  padding: 7px 14px;
  gap: 14px;
}

.mac-list-text {
  text-align: left;
  min-width: 0;
}

.mac-list-label-row {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  flex-wrap: wrap;
}

.mac-list-label {
  font-size: 13px;
  font-weight: 500;
  color: var(--mac-text);
  line-height: 1.35;
}

.mac-list-sublabel {
  font-size: 12px;
  color: var(--mac-text-secondary);
  margin-top: 2px;
  line-height: 1.35;
}

.mac-list-control {
  display: inline-flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  flex-shrink: 0;
}
</style>
