<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted } from 'vue'
import { RouterView } from 'vue-router'
import AdminAccessGate from './components/Auth/AdminAccessGate.vue'
import Sidebar from './components/Sidebar.vue'
import { refreshAdminAuthStatus, useAdminAuthState } from './services/adminAuth'

const applyTheme = () => {
  const userTheme = localStorage.getItem('theme')
  const systemPrefersDark = window.matchMedia('(prefers-color-scheme: dark)').matches
  const isDark = userTheme === 'dark' || ((!userTheme || userTheme === 'systemdefault') && systemPrefersDark)
  document.documentElement.classList.toggle('dark', isDark)
}

const authState = useAdminAuthState()
const isBootChecking = computed(() => !authState.ready)
const canRenderApp = computed(() => authState.ready && authState.authenticated)

let mediaQuery: MediaQueryList | null = null
let handleThemeChange: (() => void) | null = null
let handleWindowFocus: (() => void) | null = null

onMounted(() => {
  applyTheme()
  refreshAdminAuthStatus().catch((error) => {
    console.error('failed to refresh admin auth status', error)
  })

  mediaQuery = window.matchMedia('(prefers-color-scheme: dark)')
  handleThemeChange = () => {
    applyTheme()
  }
  mediaQuery.addEventListener('change', handleThemeChange)

  handleWindowFocus = () => {
    refreshAdminAuthStatus(true).catch((error) => {
      console.error('failed to refresh admin auth status', error)
    })
  }
  window.addEventListener('focus', handleWindowFocus)
})

onBeforeUnmount(() => {
  if (mediaQuery && handleThemeChange) {
    mediaQuery.removeEventListener('change', handleThemeChange)
  }
  if (handleWindowFocus) {
    window.removeEventListener('focus', handleWindowFocus)
  }
})
</script>

<template>
  <div v-if="isBootChecking" class="boot-check-shell" aria-live="polite">
    <div class="boot-brand">
      <span class="boot-spinner" aria-hidden="true"></span>
      <span class="boot-title">CodeSwitch R</span>
    </div>
  </div>
  <AdminAccessGate v-else-if="!canRenderApp" />
  <div v-else class="app-layout">
    <Sidebar />
    <main class="main-content">
      <RouterView v-slot="{ Component }">
        <keep-alive>
          <component :is="Component" />
        </keep-alive>
      </RouterView>
    </main>
  </div>
</template>

<style scoped>
.boot-check-shell {
  min-height: 100vh;
  width: 100vw;
  display: grid;
  place-items: center;
  background: var(--app-background);
}

.boot-brand {
  display: inline-flex;
  align-items: center;
  gap: 10px;
  padding: 10px 16px;
  border-radius: 10px;
  background: var(--mac-surface);
  border: 1px solid var(--mac-border);
  color: var(--mac-text);
  font-size: 13px;
  font-weight: 600;
}

.boot-spinner {
  width: 15px;
  height: 15px;
  border-radius: 50%;
  border: 2px solid color-mix(in srgb, var(--mac-accent) 22%, transparent);
  border-top-color: var(--mac-accent);
  animation: boot-spin 0.8s linear infinite;
}

@keyframes boot-spin {
  to {
    transform: rotate(360deg);
  }
}

.app-layout {
  display: flex;
  height: 100vh;
  width: 100vw;
  overflow: hidden;
  background: var(--app-background);
}

.main-content {
  flex: 1;
  min-width: 0;
  overflow-y: auto;
  background: var(--mac-bg);
}

@media (max-width: 768px) {
  .main-content {
    padding-top: 44px;
  }
}
</style>
