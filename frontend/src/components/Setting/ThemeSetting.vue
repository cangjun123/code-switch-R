<script setup lang="ts">
import { ref, onMounted, onActivated, onBeforeUnmount } from 'vue'
import { setTheme, getCurrentTheme } from '../../utils/ThemeManager'

const themevalue = ref<'light' | 'dark'>(getCurrentTheme())
let observer: MutationObserver | null = null

const syncFromDom = () => {
  themevalue.value = document.documentElement.classList.contains('dark') ? 'dark' : getCurrentTheme()
}

const themeChange = () => {
  setTheme(themevalue.value)
}

onMounted(() => {
  syncFromDom()
  observer = new MutationObserver(syncFromDom)
  observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
})

onActivated(() => {
  syncFromDom()
})

onBeforeUnmount(() => {
  observer?.disconnect()
})
</script>

<template>
  <select class="mac-select" v-model="themevalue" @change="themeChange">
    <option value="light">{{ $t('components.themesetting.select.opt_light') }}</option>
    <option value="dark">{{ $t('components.themesetting.select.opt_dark') }}</option>
  </select>
</template>
