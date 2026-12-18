<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { logoutAdmin, updateAdminCredentials, useAdminAuthState } from '../../services/adminAuth'
import { extractErrorMessage } from '../../utils/error'
import { showToast } from '../../utils/toast'
import CollapsibleSection from '../common/CollapsibleSection.vue'

const { t } = useI18n()
const router = useRouter()
const authState = useAdminAuthState()

const currentPassword = ref('')
const newUsername = ref('')
const newPassword = ref('')
const credentialsBusy = ref(false)

const handleUpdateCredentials = async () => {
  if (credentialsBusy.value) return
  credentialsBusy.value = true
  try {
    await updateAdminCredentials(currentPassword.value, newUsername.value.trim(), newPassword.value)
    currentPassword.value = ''
    newUsername.value = ''
    newPassword.value = ''
    showToast(t('auth.security.updateSuccess'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.updateFailed')), 'error')
  } finally {
    credentialsBusy.value = false
  }
}

const handleLogout = async () => {
  if (credentialsBusy.value) return
  credentialsBusy.value = true
  try {
    await logoutAdmin()
    showToast(t('auth.security.logoutSuccess'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.logoutFailed')), 'error')
  } finally {
    credentialsBusy.value = false
  }
}
</script>

<template>
  <CollapsibleSection
    :title="t('auth.security.adminCardTitle')"
    :badge="authState.username || 'admin'"
    storage-key="securityAdmin"
    :default-collapsed="true"
  >
    <div class="admin-sec-body">
      <div class="admin-grid">
        <label class="form-field">
          <span>{{ t('auth.fields.currentPassword') }}</span>
          <input
            v-model="currentPassword"
            class="base-input"
            type="password"
            autocomplete="current-password"
            :placeholder="t('auth.placeholders.currentPassword')"
            :disabled="credentialsBusy"
          />
        </label>
        <label class="form-field">
          <span>{{ t('auth.fields.newUsername') }}</span>
          <input
            v-model="newUsername"
            class="base-input"
            type="text"
            autocomplete="username"
            :placeholder="t('auth.placeholders.newUsername')"
            :disabled="credentialsBusy"
          />
        </label>
        <label class="form-field">
          <span>{{ t('auth.fields.newPassword') }}</span>
          <input
            v-model="newPassword"
            class="base-input"
            type="password"
            autocomplete="new-password"
            :placeholder="t('auth.placeholders.newPassword')"
            :disabled="credentialsBusy"
          />
        </label>
      </div>
      <div class="admin-actions">
        <button type="button" class="secondary-btn" @click="router.push('/keys')">
          🔑 {{ t('sidebar.apiKeys') }} / {{ t('auth.security.pricesTitle') }} →
        </button>
        <div class="admin-actions-right">
          <button type="button" class="secondary-btn" :disabled="credentialsBusy" @click="handleLogout">
            {{ t('auth.security.logout') }}
          </button>
          <button type="button" class="btn btn-primary" :disabled="credentialsBusy" @click="handleUpdateCredentials">
            {{ credentialsBusy ? t('auth.security.updating') : t('auth.security.update') }}
          </button>
        </div>
      </div>
    </div>
  </CollapsibleSection>
</template>

<style scoped>
.admin-sec-body {
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.admin-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
}

.admin-actions {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}

.admin-actions-right {
  display: inline-flex;
  gap: 8px;
}

@media (max-width: 768px) {
  .admin-grid {
    grid-template-columns: 1fr;
  }
}
</style>
