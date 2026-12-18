<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { initializeAdmin, loginAdmin, useAdminAuthState } from '../../services/adminAuth'
import { getCurrentTheme, setTheme } from '../../utils/ThemeManager'
import { extractErrorMessage } from '../../utils/error'
import { showToast } from '../../utils/toast'

const { t, locale } = useI18n()
const authState = useAdminAuthState()

const username = ref('')
const password = ref('')
const confirmPassword = ref('')
const setupToken = ref('')
const showPassword = ref(false)
const submitting = ref(false)
const inlineError = ref('')

const isSetupMode = computed(() => !authState.initialized)
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const isDark = ref(document.documentElement.classList.contains('dark'))

onMounted(() => {
  isDark.value = document.documentElement.classList.contains('dark')
})

const toggleTheme = () => {
  const cur = getCurrentTheme()
  const currentlyDark = document.documentElement.classList.contains('dark')
  const next = cur === 'systemdefault' ? (currentlyDark ? 'light' : 'dark') : currentlyDark ? 'light' : 'dark'
  setTheme(next)
  isDark.value = document.documentElement.classList.contains('dark')
}

const toggleLocale = () => {
  const next = isZh.value ? 'en' : 'zh'
  locale.value = next
  localStorage.setItem('language', next)
}

const submit = async () => {
  if (submitting.value) return
  inlineError.value = ''

  if (isSetupMode.value && password.value !== confirmPassword.value) {
    inlineError.value = t('auth.errors.passwordMismatch')
    showToast(inlineError.value, 'error')
    return
  }

  submitting.value = true
  try {
    if (isSetupMode.value) {
      await initializeAdmin(username.value.trim(), password.value, setupToken.value.trim())
      showToast(t('auth.setup.success'), 'success')
    } else {
      await loginAdmin(username.value.trim(), password.value)
      showToast(t('auth.login.success'), 'success')
    }
    password.value = ''
    confirmPassword.value = ''
    setupToken.value = ''
  } catch (error) {
    inlineError.value = extractErrorMessage(error, t('auth.errors.requestFailed'))
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div class="auth-shell">
    <!-- Ambient Architectural Grid & Glow -->
    <div class="auth-backdrop-grid" aria-hidden="true"></div>
    <div class="auth-glow auth-glow-primary" aria-hidden="true"></div>
    <div class="auth-glow auth-glow-secondary" aria-hidden="true"></div>

    <!-- Corner Quick Controls -->
    <div class="auth-corner-bar">
      <button type="button" class="corner-pill" @click="toggleLocale">
        {{ isZh ? 'EN' : '中文' }}
      </button>
      <button type="button" class="corner-pill" :aria-label="t('components.main.controls.theme')" @click="toggleTheme">
        <svg v-if="isDark" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
          <circle cx="12" cy="12" r="4" />
          <path d="M12 3v2m0 14v2m9-9h-2M5 12H3m14.95 6.95-1.41-1.41M7.46 7.46 6.05 6.05m12.9 0-1.41 1.41M7.46 16.54l-1.41 1.41" stroke-linecap="round" />
        </svg>
        <svg v-else viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
          <path d="M21 12.79A9 9 0 1 1 11.21 3a7 7 0 0 0 9.79 9.79z" />
        </svg>
      </button>
    </div>

    <!-- Main Crafted Console Card -->
    <section class="auth-card">
      <div class="auth-card-topline" aria-hidden="true"></div>

      <!-- Brand Emblem & Identity -->
      <header class="auth-header">
        <div class="emblem-outer">
          <div class="emblem-tile" aria-hidden="true">
            <svg viewBox="0 0 24 24" fill="none">
              <path d="M4.5 7.5h5L13 12l-3.5 4.5h-5" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" />
              <path d="M13 7.5h6.5M13 16.5h6.5" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" />
              <circle cx="13" cy="12" r="2" fill="currentColor" />
            </svg>
          </div>
        </div>
        <div class="brand-copy">
          <h1 class="brand-name">CodeSwitch <span class="brand-r">R</span></h1>
          <p class="brand-tagline">
            {{
              isSetupMode
                ? t('auth.setup.title')
                : isZh
                  ? '统一多端 AI 路由与容灾网关控制台'
                  : 'Unified AI Relay & Routing Console'
            }}
          </p>
        </div>

        <div class="capability-strip" aria-hidden="true">
          <span class="cap-pill">
            <span class="cap-dot sky"></span>{{ isZh ? '多协议统一转发' : 'Multi-Protocol' }}
          </span>
          <span class="cap-pill">
            <span class="cap-dot emerald"></span>{{ isZh ? '无感秒级容灾' : 'Fast Failover' }}
          </span>
          <span class="cap-pill">
            <span class="cap-dot violet"></span>{{ isZh ? '降智哨兵防护' : 'Sentinel Guard' }}
          </span>
        </div>
      </header>

      <!-- Loading State -->
      <div v-if="!authState.ready || authState.loading" class="auth-loading">
        <span class="auth-spinner" aria-hidden="true"></span>
        <span>{{ t('auth.statusChecking') }}</span>
      </div>

      <!-- Login / Setup Form -->
      <form v-else class="auth-form" @submit.prevent="submit">
        <div v-if="inlineError" class="auth-error-banner" role="alert">
          <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.8">
            <circle cx="10" cy="10" r="7.5" />
            <path d="M10 6.5v4M10 13.5h.01" stroke-linecap="round" />
          </svg>
          <span>{{ inlineError }}</span>
        </div>

        <label class="auth-field">
          <span class="field-label">{{ t('auth.fields.username') }}</span>
          <div class="input-shell">
            <svg class="field-icon" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.6">
              <circle cx="10" cy="6.8" r="3.2" />
              <path d="M4.2 16.5c1.1-2.6 3.3-4 5.8-4s4.7 1.4 5.8 4" stroke-linecap="round" />
            </svg>
            <input
              v-model="username"
              class="auth-input"
              type="text"
              autocomplete="username"
              :placeholder="t('auth.placeholders.username')"
              :disabled="submitting"
              required
              @input="inlineError = ''"
            />
          </div>
        </label>

        <label class="auth-field">
          <span class="field-label">{{ t('auth.fields.password') }}</span>
          <div class="input-shell">
            <svg class="field-icon" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.6">
              <rect x="4.5" y="9" width="11" height="7.5" rx="2" />
              <path d="M7 9V6.8a3 3 0 0 1 6 0V9" stroke-linecap="round" />
            </svg>
            <input
              v-model="password"
              class="auth-input has-trailing"
              :type="showPassword ? 'text' : 'password'"
              autocomplete="current-password"
              :placeholder="t('auth.placeholders.password')"
              :disabled="submitting"
              required
              @input="inlineError = ''"
            />
            <button
              type="button"
              class="eye-btn"
              :aria-label="showPassword ? 'Hide password' : 'Show password'"
              tabindex="-1"
              @click="showPassword = !showPassword"
            >
              <svg v-if="showPassword" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.6">
                <path d="M3 3l14 14M8.6 8.6a2 2 0 0 0 2.8 2.8" stroke-linecap="round" />
                <path d="M5.2 5.4C3.5 6.6 2.3 8.3 1.8 10c1.2 3.6 4.4 6 8.2 6 1.6 0 3-.4 4.3-1.2M10 4c3.8 0 7 2.4 8.2 6-.5 1.3-1.2 2.5-2.2 3.4" stroke-linecap="round" />
              </svg>
              <svg v-else viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.6">
                <path d="M1.8 10C3 6.4 6.2 4 10 4s7 2.4 8.2 6c-1.2 3.6-4.4 6-8.2 6s-7-2.4-8.2-6z" />
                <circle cx="10" cy="10" r="2.5" />
              </svg>
            </button>
          </div>
        </label>

        <label v-if="isSetupMode" class="auth-field">
          <span class="field-label">{{ t('auth.fields.confirmPassword') }}</span>
          <div class="input-shell">
            <svg class="field-icon" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.6">
              <path d="M5.5 10.5l3 3 6-6.5" stroke-linecap="round" stroke-linejoin="round" />
            </svg>
            <input
              v-model="confirmPassword"
              class="auth-input"
              :type="showPassword ? 'text' : 'password'"
              autocomplete="new-password"
              :placeholder="t('auth.placeholders.confirmPassword')"
              :disabled="submitting"
              required
            />
          </div>
        </label>

        <label v-if="isSetupMode" class="auth-field">
          <span class="field-label">{{ t('auth.fields.setupToken') }}</span>
          <div class="input-shell">
            <svg class="field-icon" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.6">
              <circle cx="7.5" cy="12.5" r="3" />
              <path d="M9.8 10.2L16 4m-2.5 2.5L15 8" stroke-linecap="round" />
            </svg>
            <input
              v-model="setupToken"
              class="auth-input"
              type="password"
              autocomplete="one-time-code"
              :placeholder="t('auth.placeholders.setupToken')"
              :disabled="submitting"
            />
          </div>
        </label>

        <button class="auth-submit" type="submit" :disabled="submitting">
          <span v-if="submitting" class="btn-spinner" aria-hidden="true"></span>
          <span>
            {{
              submitting
                ? isSetupMode
                  ? t('auth.setup.submitting')
                  : t('auth.login.submitting')
                : isSetupMode
                  ? t('auth.setup.submit')
                  : isZh
                    ? '进入控制台'
                    : t('auth.login.submit')
            }}
          </span>
          <svg v-if="!submitting" class="submit-arrow" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.9">
            <path d="M4.5 10h11M11 5.5L15.5 10 11 14.5" stroke-linecap="round" stroke-linejoin="round" />
          </svg>
        </button>
      </form>

      <!-- Subtle Live Gateway Footer -->
      <footer class="auth-footer">
        <span class="footer-status">
          <span class="live-pulse"></span>
          <span>{{ isZh ? '网关监听就绪 · :18101' : 'Relay Active · :18101' }}</span>
        </span>
        <span class="footer-sec">
          <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4">
            <path d="M8 1.8l5 2v3.6c0 3.2-2.1 5.9-5 6.8-2.9-.9-5-3.6-5-6.8V3.8l5-2z" />
          </svg>
          <span>{{ isZh ? '受保护会话' : 'Protected' }}</span>
        </span>
      </footer>
    </section>
  </div>
</template>

<style scoped>
.auth-shell {
  position: relative;
  min-height: 100vh;
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px 16px;
  overflow: hidden;
  background: var(--app-background);
  box-sizing: border-box;
}

.auth-backdrop-grid {
  position: absolute;
  inset: 0;
  background-image:
    linear-gradient(to right, rgba(148, 163, 184, 0.13) 1px, transparent 1px),
    linear-gradient(to bottom, rgba(148, 163, 184, 0.13) 1px, transparent 1px);
  background-size: 28px 28px;
  mask-image: radial-gradient(ellipse 68% 62% at 50% 48%, #000 32%, transparent 100%);
  -webkit-mask-image: radial-gradient(ellipse 68% 62% at 50% 48%, #000 32%, transparent 100%);
  pointer-events: none;
}

html.dark .auth-backdrop-grid {
  background-image:
    linear-gradient(to right, rgba(255, 255, 255, 0.055) 1px, transparent 1px),
    linear-gradient(to bottom, rgba(255, 255, 255, 0.055) 1px, transparent 1px);
}

.auth-glow {
  position: absolute;
  border-radius: 50%;
  filter: blur(72px);
  pointer-events: none;
  opacity: 0.55;
}

.auth-glow-primary {
  width: 420px;
  height: 420px;
  top: -120px;
  left: calc(50% - 320px);
  background: radial-gradient(circle, rgba(10, 132, 255, 0.28) 0%, transparent 70%);
}

.auth-glow-secondary {
  width: 380px;
  height: 380px;
  bottom: -130px;
  right: calc(50% - 310px);
  background: radial-gradient(circle, rgba(16, 185, 129, 0.2) 0%, transparent 70%);
}

.auth-corner-bar {
  position: fixed;
  top: 16px;
  right: 18px;
  z-index: 10;
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.corner-pill {
  height: 30px;
  min-width: 32px;
  padding: 0 10px;
  border-radius: 8px;
  border: 1px solid var(--mac-border);
  background: color-mix(in srgb, var(--mac-surface) 85%, transparent);
  backdrop-filter: blur(10px);
  color: var(--mac-text-secondary);
  font-size: 12px;
  font-weight: 600;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  transition: border-color 0.15s ease, color 0.15s ease;
}

.corner-pill:hover {
  color: var(--mac-text);
  border-color: color-mix(in srgb, var(--mac-accent) 45%, var(--mac-border));
}

.corner-pill svg {
  width: 15px;
  height: 15px;
}

.auth-card {
  position: relative;
  z-index: 2;
  width: min(416px, 100%);
  border-radius: 16px;
  border: 1px solid var(--mac-border);
  background: color-mix(in srgb, var(--mac-surface) 92%, transparent);
  backdrop-filter: blur(16px);
  box-shadow:
    0 20px 50px rgba(15, 23, 42, 0.1),
    0 1px 0 rgba(255, 255, 255, 0.5) inset;
  padding: 28px 26px 18px;
  box-sizing: border-box;
  overflow: hidden;
}

html.dark .auth-card {
  background: color-mix(in srgb, var(--mac-surface) 90%, transparent);
  box-shadow:
    0 24px 60px rgba(0, 0, 0, 0.48),
    0 1px 0 rgba(255, 255, 255, 0.06) inset;
}

.auth-card-topline {
  position: absolute;
  top: 0;
  left: 16%;
  right: 16%;
  height: 2px;
  background: linear-gradient(90deg, transparent, var(--mac-accent), #10b981, transparent);
  opacity: 0.85;
}

.auth-header {
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
  gap: 10px;
  margin-bottom: 22px;
}

.emblem-outer {
  padding: 5px;
  border-radius: 15px;
  background: linear-gradient(135deg, rgba(10, 132, 255, 0.14), rgba(16, 185, 129, 0.12));
  border: 1px solid color-mix(in srgb, var(--mac-accent) 22%, transparent);
}

.emblem-tile {
  width: 42px;
  height: 42px;
  border-radius: 11px;
  background: linear-gradient(135deg, #0a84ff 0%, #2563eb 65%, #0ea5e9 100%);
  color: #ffffff;
  display: grid;
  place-items: center;
  box-shadow: 0 6px 18px rgba(10, 132, 255, 0.32);
}

.emblem-tile svg {
  width: 23px;
  height: 23px;
}

.brand-copy {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.brand-name {
  margin: 0;
  font-size: 20px;
  font-weight: 700;
  letter-spacing: -0.025em;
  color: var(--mac-text);
}

.brand-r {
  color: var(--mac-accent);
}

.brand-tagline {
  margin: 0;
  font-size: 12.5px;
  color: var(--mac-text-secondary);
}

.capability-strip {
  display: flex;
  align-items: center;
  justify-content: center;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 2px;
}

.cap-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2.5px 8.5px;
  border-radius: 999px;
  background: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
  font-size: 11px;
  font-weight: 500;
  color: var(--mac-text-secondary);
}

.cap-dot {
  width: 5.5px;
  height: 5.5px;
  border-radius: 50%;
}

.cap-dot.sky { background: #0a84ff; }
.cap-dot.emerald { background: #10b981; }
.cap-dot.violet { background: #8b5cf6; }

.auth-loading {
  min-height: 150px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  color: var(--mac-text-secondary);
  font-size: 13px;
}

.auth-spinner,
.btn-spinner {
  width: 22px;
  height: 22px;
  border-radius: 50%;
  border: 2px solid rgba(10, 132, 255, 0.2);
  border-top-color: var(--mac-accent);
  animation: auth-spin 0.8s linear infinite;
}

.btn-spinner {
  width: 15px;
  height: 15px;
  border-color: rgba(255, 255, 255, 0.35);
  border-top-color: #fff;
}

.auth-form {
  display: flex;
  flex-direction: column;
  gap: 13px;
}

.auth-error-banner {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 11px;
  border-radius: 8px;
  background: rgba(239, 68, 68, 0.1);
  border: 1px solid rgba(239, 68, 68, 0.3);
  color: #ef4444;
  font-size: 12.5px;
  line-height: 1.4;
}

html.dark .auth-error-banner {
  color: #f87171;
}

.auth-error-banner svg {
  width: 15px;
  height: 15px;
  flex-shrink: 0;
}

.auth-field {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.field-label {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--mac-text);
}

.input-shell {
  position: relative;
  display: flex;
  align-items: center;
}

.field-icon {
  position: absolute;
  left: 11px;
  width: 16px;
  height: 16px;
  color: var(--mac-text-secondary);
  pointer-events: none;
}

.auth-input {
  width: 100%;
  height: 38px;
  padding: 0 12px 0 35px;
  border-radius: 9px;
  border: 1px solid var(--mac-border);
  background: var(--mac-surface-strong);
  color: var(--mac-text);
  font-family: inherit;
  font-size: 13.5px;
  box-sizing: border-box;
  transition: border-color 0.15s ease, box-shadow 0.15s ease, background 0.15s ease;
}

.auth-input.has-trailing {
  padding-right: 36px;
}

.auth-input:focus {
  outline: none;
  border-color: var(--mac-accent);
  background: var(--mac-surface);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--mac-accent) 20%, transparent);
}

.eye-btn {
  position: absolute;
  right: 6px;
  width: 28px;
  height: 28px;
  padding: 0;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--mac-text-secondary);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
}

.eye-btn:hover {
  color: var(--mac-text);
  background: var(--mac-surface-hover);
}

.eye-btn svg {
  width: 15px;
  height: 15px;
}

.auth-submit {
  margin-top: 4px;
  height: 38px;
  border: none;
  border-radius: 9px;
  background: linear-gradient(135deg, #0a84ff 0%, #2563eb 100%);
  color: #ffffff;
  font-size: 13.5px;
  font-weight: 600;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 7px;
  cursor: pointer;
  box-shadow: 0 6px 18px rgba(10, 132, 255, 0.28);
  transition: transform 0.15s ease, filter 0.15s ease, box-shadow 0.15s ease;
}

.auth-submit:hover:not(:disabled) {
  filter: brightness(1.05);
  transform: translateY(-0.5px);
}

.auth-submit:disabled {
  opacity: 0.65;
  cursor: wait;
  box-shadow: none;
}

.submit-arrow {
  width: 15px;
  height: 15px;
}

.auth-footer {
  margin-top: 20px;
  padding-top: 13px;
  border-top: 1px solid var(--mac-divider);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 11.5px;
  color: var(--mac-text-secondary);
}

.footer-status,
.footer-sec {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}

.footer-sec svg {
  width: 13px;
  height: 13px;
  color: var(--mac-accent);
}

.live-pulse {
  width: 6.5px;
  height: 6.5px;
  border-radius: 50%;
  background: #10b981;
  box-shadow: 0 0 0 3px rgba(16, 185, 129, 0.18);
}

@keyframes auth-spin {
  to {
    transform: rotate(360deg);
  }
}
</style>
