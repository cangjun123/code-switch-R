<script setup lang="ts">
import { computed, ref, onMounted, onUnmounted } from 'vue'
import { useRouter, useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { fetchCurrentVersion } from '../services/version'
import { logoutAdmin, useAdminAuthState } from '../services/adminAuth'
import { getCurrentTheme, setTheme } from '../utils/ThemeManager'
import { showToast } from '../utils/toast'

const router = useRouter()
const route = useRoute()
const { t } = useI18n()
const authState = useAdminAuthState()

const isMobile = ref(false)
const isMobileOpen = ref(false)
let mobileMedia: MediaQueryList | null = null
const onMediaChange = (e: MediaQueryListEvent) => {
  isMobile.value = e.matches
  if (!e.matches) isMobileOpen.value = false
}
const toggleMobile = () => {
  isMobileOpen.value = !isMobileOpen.value
}

const appVersion = ref('...')
const isDark = ref(document.documentElement.classList.contains('dark'))
const syncThemeFlag = () => {
  isDark.value = document.documentElement.classList.contains('dark')
}

const toggleQuickTheme = () => {
  setTheme(getCurrentTheme() === 'dark' ? 'light' : 'dark')
  syncThemeFlag()
}

const SIDEBAR_COLLAPSED_KEY = 'sidebar-collapsed'
const isCollapsed = ref(false)
const showLabels = computed(() => !isCollapsed.value || isMobile.value)

let themeObserver: MutationObserver | null = null

onMounted(async () => {
  const saved = localStorage.getItem(SIDEBAR_COLLAPSED_KEY)
  if (saved !== null) {
    isCollapsed.value = saved === 'true'
  }
  mobileMedia = window.matchMedia('(max-width: 768px)')
  isMobile.value = mobileMedia.matches
  mobileMedia.addEventListener('change', onMediaChange)

  syncThemeFlag()
  themeObserver = new MutationObserver(syncThemeFlag)
  themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })

  try {
    appVersion.value = await fetchCurrentVersion()
  } catch {
    appVersion.value = 'v?.?.?'
  }
})

onUnmounted(() => {
  mobileMedia?.removeEventListener('change', onMediaChange)
  themeObserver?.disconnect()
})

const toggleCollapse = () => {
  isCollapsed.value = !isCollapsed.value
  localStorage.setItem(SIDEBAR_COLLAPSED_KEY, String(isCollapsed.value))
}

interface NavItem {
  path: string
  icon: string
  labelKey: string
}

const navItems: NavItem[] = [
  { path: '/', icon: 'providers', labelKey: 'sidebar.home' },
  { path: '/keys', icon: 'keys', labelKey: 'sidebar.apiKeys' },
  { path: '/logs', icon: 'bar-chart', labelKey: 'sidebar.logs' },
  { path: '/availability', icon: 'activity', labelKey: 'sidebar.availability' },
  { path: '/speedtest', icon: 'zap', labelKey: 'sidebar.speedtest' },
  { path: '/console', icon: 'terminal', labelKey: 'sidebar.console' },
  { path: '/settings', icon: 'settings', labelKey: 'sidebar.settings' },
]

const currentPath = computed(() => route.path)

const navigate = (path: string) => {
  router.push(path)
  if (isMobile.value) isMobileOpen.value = false
}

const handleQuickLogout = async () => {
  try {
    await logoutAdmin()
    showToast(t('auth.security.logoutSuccess'), 'success')
  } catch {
    showToast(t('auth.security.logoutFailed'), 'error')
  }
}
</script>

<template>
  <div
    v-if="isMobile"
    class="sidebar-backdrop"
    :class="{ visible: isMobileOpen }"
    @click="isMobileOpen = false"
  ></div>

  <div v-if="isMobile" class="mobile-topbar">
    <div class="mobile-topbar-left">
      <button type="button" class="hamburger-btn" aria-label="menu" @click="toggleMobile">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
          <line x1="3" y1="6" x2="21" y2="6"></line>
          <line x1="3" y1="12" x2="21" y2="12"></line>
          <line x1="3" y1="18" x2="21" y2="18"></line>
        </svg>
      </button>
      <span class="mobile-brand">CodeSwitch R</span>
    </div>
    <button
      type="button"
      class="hamburger-btn"
      :aria-label="t('components.main.controls.theme')"
      @click="toggleQuickTheme"
    >
      <svg v-if="isDark" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
        <circle cx="12" cy="12" r="4"></circle>
        <path d="M12 3v2m0 14v2m9-9h-2M5 12H3m14.95 6.95-1.41-1.41M7.46 7.46 6.05 6.05m12.9 0-1.41 1.41M7.46 16.54l-1.41 1.41" stroke-linecap="round"></path>
      </svg>
      <svg v-else viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
        <path d="M21 12.79A9 9 0 1 1 11.21 3a7 7 0 0 0 9.79 9.79z"></path>
      </svg>
    </button>
  </div>

  <nav
    class="mac-sidebar"
    :class="{
      collapsed: isCollapsed && !isMobile,
      mobile: isMobile,
      'mobile-open': isMobile && isMobileOpen,
    }"
  >
    <div class="sidebar-header">
      <div v-if="showLabels" class="brand-wrap">
        <span class="brand-mark" aria-hidden="true">
          <svg viewBox="0 0 20 20" fill="none">
            <path d="M4 6.5h4.5L11.5 10l-3 3.5H4" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" />
            <path d="M11.5 6.5H16M11.5 13.5H16" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" />
            <circle cx="11.5" cy="10" r="1.5" fill="currentColor" />
          </svg>
        </span>
        <div class="brand-text">
          <span class="sidebar-title">CodeSwitch R</span>
          <span class="gateway-mini-status">
            <span class="status-dot"></span>{{ t('sidebar.gatewayRunning') }}
          </span>
        </div>
      </div>
      <button
        v-if="!isMobile"
        type="button"
        class="collapse-btn"
        :title="isCollapsed ? 'Expand' : 'Collapse'"
        @click="toggleCollapse"
      >
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
          <polyline v-if="isCollapsed" points="9 18 15 12 9 6"></polyline>
          <polyline v-else points="15 18 9 12 15 6"></polyline>
        </svg>
      </button>
    </div>

    <div class="nav-list">
      <button
        v-for="item in navItems"
        :key="item.path"
        type="button"
        class="nav-item"
        :class="{ active: currentPath === item.path }"
        :title="!showLabels ? t(item.labelKey) : ''"
        @click="navigate(item.path)"
      >
        <!-- Providers -->
        <svg v-if="item.icon === 'providers'" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
          <rect x="3" y="4" width="18" height="6" rx="1.8"></rect>
          <rect x="3" y="14" width="18" height="6" rx="1.8"></rect>
          <circle cx="7" cy="7" r="1" fill="currentColor"></circle>
          <circle cx="7" cy="17" r="1" fill="currentColor"></circle>
        </svg>

        <!-- API Keys -->
        <svg v-else-if="item.icon === 'keys'" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
          <circle cx="8" cy="15" r="4"></circle>
          <path d="M10.85 12.15L19 4"></path>
          <path d="M18 5l2 2"></path>
          <path d="M15 8l2 2"></path>
        </svg>

        <!-- Activity -->
        <svg v-else-if="item.icon === 'activity'" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
          <polyline points="22 12 18 12 15 21 9 3 6 12 2 12"></polyline>
        </svg>

        <!-- Zap -->
        <svg v-else-if="item.icon === 'zap'" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
          <polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2"></polygon>
        </svg>

        <!-- Bar Chart -->
        <svg v-else-if="item.icon === 'bar-chart'" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round">
          <line x1="12" y1="20" x2="12" y2="10"></line>
          <line x1="18" y1="20" x2="18" y2="4"></line>
          <line x1="6" y1="20" x2="6" y2="14"></line>
        </svg>

        <!-- Terminal -->
        <svg v-else-if="item.icon === 'terminal'" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
          <polyline points="4 17 10 11 4 5"></polyline>
          <line x1="12" y1="19" x2="20" y2="19"></line>
        </svg>

        <!-- Settings -->
        <svg v-else-if="item.icon === 'settings'" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
          <circle cx="12" cy="12" r="3"></circle>
          <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"></path>
        </svg>

        <span v-if="showLabels" class="nav-label">{{ t(item.labelKey) }}</span>
      </button>
    </div>

    <div class="sidebar-footer">
      <template v-if="showLabels">
        <div class="footer-user-row">
          <span class="footer-user" :title="authState.username || 'admin'">
            <span class="user-avatar">{{ (authState.username || 'A').slice(0, 1).toUpperCase() }}</span>
            <span class="user-name">{{ authState.username || 'admin' }}</span>
          </span>
          <div class="footer-mini-actions">
            <button
              type="button"
              class="footer-icon-btn"
              :title="t('components.main.controls.theme')"
              @click="toggleQuickTheme"
            >
              <svg v-if="isDark" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
                <circle cx="12" cy="12" r="4"></circle>
                <path d="M12 3v2m0 14v2m9-9h-2M5 12H3m14.95 6.95-1.41-1.41M7.46 7.46 6.05 6.05m12.9 0-1.41 1.41M7.46 16.54l-1.41 1.41" stroke-linecap="round"></path>
              </svg>
              <svg v-else viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
                <path d="M21 12.79A9 9 0 1 1 11.21 3a7 7 0 0 0 9.79 9.79z"></path>
              </svg>
            </button>
            <button
              type="button"
              class="footer-icon-btn"
              :title="t('auth.security.logout')"
              @click="handleQuickLogout"
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
                <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"></path>
                <polyline points="16 17 21 12 16 7"></polyline>
                <line x1="21" y1="12" x2="9" y2="12"></line>
              </svg>
            </button>
          </div>
        </div>
        <div class="footer-version-row">
          <span class="version">{{ appVersion }}</span>
          <span class="port-tag">:18101</span>
        </div>
      </template>
      <template v-else>
        <button
          type="button"
          class="footer-icon-btn"
          :title="t('auth.security.logout')"
          @click="handleQuickLogout"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
            <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"></path>
            <polyline points="16 17 21 12 16 7"></polyline>
            <line x1="21" y1="12" x2="9" y2="12"></line>
          </svg>
        </button>
      </template>
    </div>
  </nav>
</template>

<style scoped>
.mac-sidebar {
  width: 180px;
  min-width: 180px;
  background: var(--mac-sidebar);
  border-right: 1px solid var(--mac-sidebar-border);
  display: flex;
  flex-direction: column;
  height: 100%;
  overflow: hidden;
  transition: width 0.18s ease, min-width 0.18s ease;
}

.mac-sidebar.collapsed {
  width: 50px;
  min-width: 50px;
}

.sidebar-header {
  padding: 12px 10px 11px 12px;
  border-bottom: 1px solid var(--mac-sidebar-border);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-height: 50px;
  box-sizing: border-box;
}

.mac-sidebar.collapsed .sidebar-header {
  padding: 12px 0;
  justify-content: center;
}

.brand-wrap {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.brand-mark {
  width: 26px;
  height: 26px;
  border-radius: 7px;
  background: linear-gradient(135deg, #0a84ff 0%, #2563eb 100%);
  color: #fff;
  display: grid;
  place-items: center;
  flex-shrink: 0;
  box-shadow: 0 2px 6px rgba(10, 132, 255, 0.25);
}

.brand-mark svg {
  width: 15px;
  height: 15px;
}

.brand-text {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.sidebar-title {
  font-size: 14px;
  font-weight: 700;
  color: var(--mac-text);
  letter-spacing: -0.015em;
  line-height: 1.2;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.gateway-mini-status {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 11px;
  color: var(--mac-text-secondary);
  line-height: 1.25;
  margin-top: 1px;
}

.status-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: #10b981;
  box-shadow: 0 0 0 2px rgba(16, 185, 129, 0.18);
}

.collapse-btn {
  width: 24px;
  height: 24px;
  padding: 0;
  border: none;
  background: transparent;
  border-radius: 6px;
  color: var(--mac-text-secondary);
  cursor: pointer;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  transition: background 0.15s ease, color 0.15s ease;
  flex-shrink: 0;
}

.collapse-btn:hover {
  background: var(--mac-surface-hover);
  color: var(--mac-text);
}

.collapse-btn svg {
  width: 14px;
  height: 14px;
}

.nav-list {
  flex: 1;
  padding: 8px 8px;
  display: flex;
  flex-direction: column;
  gap: 2px;
  overflow-y: auto;
}

.mac-sidebar.collapsed .nav-list {
  padding: 8px 6px;
}

.nav-item {
  display: flex;
  align-items: center;
  gap: 9px;
  height: 34px;
  padding: 0 10px;
  border: none;
  background: transparent;
  border-radius: 7px;
  color: var(--mac-text-secondary);
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease;
  text-align: left;
  width: 100%;
  box-sizing: border-box;
}

.mac-sidebar.collapsed .nav-item {
  padding: 0;
  justify-content: center;
}

.nav-item:hover {
  background: var(--mac-surface-hover);
  color: var(--mac-text);
}

.nav-item.active {
  background: color-mix(in srgb, var(--mac-accent) 12%, transparent);
  color: var(--mac-accent);
  font-weight: 600;
}

html.dark .nav-item.active {
  background: rgba(41, 151, 255, 0.16);
  color: #5eb0ff;
}

.nav-icon {
  width: 16px;
  height: 16px;
  flex-shrink: 0;
}

.nav-label {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  flex: 1;
}

.sidebar-footer {
  padding: 8px 10px calc(10px + env(safe-area-inset-bottom, 0px));
  border-top: 1px solid var(--mac-sidebar-border);
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.mac-sidebar.collapsed .sidebar-footer {
  align-items: center;
  padding: 8px 4px;
}

.footer-user-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.footer-user {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.user-avatar {
  width: 20px;
  height: 20px;
  border-radius: 5px;
  background: color-mix(in srgb, var(--mac-accent) 16%, var(--mac-surface));
  color: var(--mac-accent);
  font-size: 11px;
  font-weight: 700;
  display: grid;
  place-items: center;
  flex-shrink: 0;
}

.user-name {
  font-size: 12px;
  font-weight: 600;
  color: var(--mac-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.footer-mini-actions {
  display: inline-flex;
  align-items: center;
  gap: 2px;
}

.footer-icon-btn {
  width: 24px;
  height: 24px;
  padding: 0;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--mac-text-secondary);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease;
}

.footer-icon-btn:hover {
  background: var(--mac-surface-hover);
  color: var(--mac-text);
}

.footer-icon-btn svg {
  width: 14px;
  height: 14px;
}

.footer-version-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--mac-text-secondary);
  opacity: 0.78;
}

.port-tag {
  padding: 0 5px;
  border-radius: 4px;
  background: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
}

.mobile-topbar {
  position: fixed;
  top: 0;
  left: 0;
  right: 0;
  height: 44px;
  z-index: 900;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 0 10px;
  background: var(--mac-surface);
  border-bottom: 1px solid var(--mac-border);
}

.mobile-topbar-left {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.mobile-brand {
  font-size: 14px;
  font-weight: 700;
  color: var(--mac-text);
}

.hamburger-btn {
  width: 32px;
  height: 32px;
  padding: 0;
  border: none;
  border-radius: 7px;
  background: transparent;
  color: var(--mac-text);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
}

.hamburger-btn svg {
  width: 18px;
  height: 18px;
}

.sidebar-backdrop {
  position: fixed;
  inset: 0;
  z-index: 950;
  background: rgba(15, 23, 42, 0.42);
  backdrop-filter: blur(2px);
  opacity: 0;
  pointer-events: none;
  transition: opacity 0.18s ease;
}

.sidebar-backdrop.visible {
  opacity: 1;
  pointer-events: auto;
}

.mac-sidebar.mobile {
  position: fixed;
  top: 0;
  left: 0;
  bottom: 0;
  z-index: 1000;
  width: 210px;
  min-width: 210px;
  transform: translateX(-100%);
  transition: transform 0.2s ease;
  box-shadow: 0 16px 40px rgba(0, 0, 0, 0.25);
}

.mac-sidebar.mobile.mobile-open {
  transform: translateX(0);
}
</style>
