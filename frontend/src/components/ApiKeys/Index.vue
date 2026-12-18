<script setup lang="ts">
import { computed, onActivated, onDeactivated, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  createCodexRelayKey,
  deleteCodexRelayKey,
  deleteCodexRelayModelPrice,
  getCodexRelayKeyQuota,
  getCodexRelayKeySecret,
  listClaudeRelayProviders,
  listCodexRelayKeys,
  listCodexRelayModelPrices,
  listCodexRelayProviders,
  listCodexRelayUnpricedModels,
  listGeminiRelayProviders,
  listImageRelayProviders,
  resetCodexRelayKeyQuota,
  updateCodexRelayKeyClaudeProviders,
  updateCodexRelayKeyGeminiProviders,
  updateCodexRelayKeyImageProviders,
  updateCodexRelayKeyName,
  updateCodexRelayKeyProviders,
  updateCodexRelayKeyQuota,
  upsertCodexRelayModelPrice,
  type CodexRelayKeyCreateResult,
  type CodexRelayKeyListItem,
  type CodexRelayModelPrice,
  type CodexRelayUnpricedModel,
  type RelayProviderKind,
} from '../../services/adminAuth'
import { extractErrorMessage } from '../../utils/error'
import { showToast } from '../../utils/toast'
import { copyText } from '../../utils/clipboard'
import BaseModal from '../common/BaseModal.vue'
import BaseButton from '../common/BaseButton.vue'

const { t } = useI18n()

type ActiveTab = 'keys' | 'prices'
const activeTab = ref<ActiveTab>('keys')
const searchQuery = ref('')
const priceSearchQuery = ref('')

const keys = ref<CodexRelayKeyListItem[]>([])
const keysLoading = ref(false)
const keyBusyId = ref('')

type QuotaMode = 'usd' | 'token'
type QuotaPeriod = 'once' | 'daily' | 'weekly' | 'monthly'
type ProviderID = number | string
type ProviderOption = { id: ProviderID; name: string; enabled: boolean }
type ProviderOptionView = ProviderOption & { unavailable?: boolean }
type AccessDraft = { restricted: boolean; allowedProviderIds: ProviderID[] }

const providerKinds: RelayProviderKind[] = ['codex', 'claude', 'gemini', 'gpt-image']
const providerKindLabel: Record<RelayProviderKind, string> = {
  codex: 'Codex',
  claude: 'Claude',
  gemini: 'Gemini',
  'gpt-image': 'GPT Image',
}

const providerKindText: Record<RelayProviderKind, { restrict: string; empty: string; loadFailed: string; scope: string }> = {
  codex: {
    restrict: 'auth.security.restrictProviders',
    empty: 'auth.security.noProviders',
    loadFailed: 'auth.security.loadProvidersFailed',
    scope: 'auth.security.codexScope',
  },
  claude: {
    restrict: 'auth.security.restrictClaudeProviders',
    empty: 'auth.security.noClaudeProviders',
    loadFailed: 'auth.security.loadClaudeProvidersFailed',
    scope: 'auth.security.claudeScope',
  },
  gemini: {
    restrict: 'auth.security.restrictGeminiProviders',
    empty: 'auth.security.noGeminiProviders',
    loadFailed: 'auth.security.loadGeminiProvidersFailed',
    scope: 'auth.security.geminiScope',
  },
  'gpt-image': {
    restrict: 'auth.security.restrictImageProviders',
    empty: 'auth.security.noImageProviders',
    loadFailed: 'auth.security.loadImageProvidersFailed',
    scope: 'auth.security.imageScope',
  },
}

const emptyKindRecord = <T,>(make: () => T): Record<RelayProviderKind, T> => ({
  codex: make(),
  claude: make(),
  gemini: make(),
  'gpt-image': make(),
})

const providers = ref<Record<RelayProviderKind, ProviderOption[]>>(emptyKindRecord(() => []))
const providersLoading = ref(false)

// Create Modal State
const createModalOpen = ref(false)
const createBusy = ref(false)
const createName = ref('')
const createQuotaMode = ref<QuotaMode>('usd')
const createTokenLimit = ref('0')
const createUsdLimit = ref('0')
const createPeriod = ref<QuotaPeriod>('once')
const createRestrictProviders = ref<Record<RelayProviderKind, boolean>>(emptyKindRecord(() => false))
const createAllowedProviderIds = ref<Record<RelayProviderKind, ProviderID[]>>(emptyKindRecord(() => []))

// One-time Secret Modal
const createdKey = ref<CodexRelayKeyCreateResult | null>(null)
const closeCreatedModal = () => {
  createdKey.value = null
}

// Edit Key Modal State
const editingKey = ref<CodexRelayKeyListItem | null>(null)
const editBusy = ref(false)
const quotaRefreshBusy = ref(false)
const editName = ref('')
const editQuotaMode = ref<QuotaMode>('usd')
const editTokenLimit = ref('0')
const editUsdLimit = ref('0')
const editPeriod = ref<QuotaPeriod>('once')
const editAccess = ref<Record<RelayProviderKind, AccessDraft>>(
  emptyKindRecord(() => ({ restricted: false, allowedProviderIds: [] })),
)

// Prices State
const modelPrices = ref<CodexRelayModelPrice[]>([])
const unpricedModels = ref<CodexRelayUnpricedModel[]>([])
const pricesLoading = ref(false)
const priceBusyModel = ref('')
const priceDraft = ref<CodexRelayModelPrice>({
  model: '',
  input: '0',
  cachedInput: '0',
  output: '0',
  reasoningOutput: '0',
})

const formatDateTime = (value: string) => {
  if (!value) return '--'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  })
}

const allowedIdsForKey = (key: CodexRelayKeyListItem, kind: RelayProviderKind): ProviderID[] => {
  switch (kind) {
    case 'codex':
      return key.allowedProviderIds ?? []
    case 'claude':
      return key.allowedClaudeProviderIds ?? []
    case 'gemini':
      return key.allowedGeminiProviderIds ?? []
    case 'gpt-image':
      return key.allowedImageProviderIds ?? []
  }
}

const dedicatedScopeText = (key: CodexRelayKeyListItem) => {
  const binding = key.providerBinding
  if (!binding) return ''
  const providerID: ProviderID = binding.kind === 'gemini' ? binding.providerRef ?? '' : binding.providerId
  const provider = providers.value[binding.kind]?.find((item) => item.id === providerID)
  return `${providerKindLabel[binding.kind] ?? binding.kind}: ${provider?.name ?? `#${providerID}`}`
}

const compactScopesForKey = (key: CodexRelayKeyListItem): string[] => {
  if (key.providerBinding) {
    return [dedicatedScopeText(key)]
  }
  const restricted = providerKinds
    .map((kind) => ({ kind, count: allowedIdsForKey(key, kind).length }))
    .filter((item) => item.count > 0)
  if (restricted.length === 0) {
    return [t('auth.security.allProviders')]
  }
  return restricted.map((item) => `${providerKindLabel[item.kind]} (${item.count})`)
}

const periodLabel = (period?: string) => {
  const p = period || 'once'
  return t(`auth.security.period${p.charAt(0).toUpperCase()}${p.slice(1)}`)
}

const filteredKeys = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  if (!q) return keys.value
  return keys.value.filter(
    (k) =>
      k.name.toLowerCase().includes(q) ||
      k.maskedKey.toLowerCase().includes(q) ||
      compactScopesForKey(k).some((s) => s.toLowerCase().includes(q)),
  )
})

const filteredPrices = computed(() => {
  const q = priceSearchQuery.value.trim().toLowerCase()
  if (!q) return modelPrices.value
  return modelPrices.value.filter((p) => p.model.toLowerCase().includes(q))
})

const loadKeys = async () => {
  keysLoading.value = true
  try {
    keys.value = await listCodexRelayKeys()
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.loadKeysFailed')), 'error')
  } finally {
    keysLoading.value = false
  }
}

const loadProviders = async () => {
  providersLoading.value = true
  const loaders: Record<RelayProviderKind, () => Promise<ProviderOption[]>> = {
    codex: listCodexRelayProviders,
    claude: listClaudeRelayProviders,
    gemini: listGeminiRelayProviders,
    'gpt-image': listImageRelayProviders,
  }
  await Promise.all(
    providerKinds.map(async (kind) => {
      try {
        providers.value[kind] = await loaders[kind]()
      } catch (error) {
        showToast(extractErrorMessage(error, t(providerKindText[kind].loadFailed)), 'error')
      }
    }),
  )
  providersLoading.value = false
}

const loadPrices = async () => {
  pricesLoading.value = true
  try {
    const [prices, unpriced] = await Promise.all([
      listCodexRelayModelPrices(),
      listCodexRelayUnpricedModels(),
    ])
    modelPrices.value = prices
    unpricedModels.value = unpriced
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.loadPricesFailed')), 'error')
  } finally {
    pricesLoading.value = false
  }
}

const refreshAll = async () => {
  await Promise.all([loadKeys(), loadProviders(), loadPrices()])
}

const openCreateModal = () => {
  createName.value = ''
  createQuotaMode.value = 'usd'
  createTokenLimit.value = '0'
  createUsdLimit.value = '0'
  createPeriod.value = 'once'
  createRestrictProviders.value = emptyKindRecord(() => false)
  createAllowedProviderIds.value = emptyKindRecord(() => [])
  createModalOpen.value = true
}

const handleCreateKey = async () => {
  if (createBusy.value) return
  createBusy.value = true
  try {
    let tokenLimit = 0
    let usdLimit = '0'
    if (createQuotaMode.value === 'token') {
      const tokenText = createTokenLimit.value.trim() || '0'
      tokenLimit = Number.parseInt(tokenText, 10)
      if (!/^\d+$/.test(tokenText) || !Number.isSafeInteger(tokenLimit) || tokenLimit < 0) {
        throw new Error(t('auth.security.invalidTokenLimit'))
      }
    } else {
      usdLimit = createUsdLimit.value.trim() || '0'
      if (!/^\d+(\.\d{1,9})?$/.test(usdLimit)) {
        throw new Error(t('auth.security.invalidUsdLimit'))
      }
    }
    if (
      providerKinds.some(
        (kind) => createRestrictProviders.value[kind] && createAllowedProviderIds.value[kind].length === 0,
      )
    ) {
      throw new Error(t('auth.security.selectProviderRequired'))
    }
    const createAllowed = (kind: RelayProviderKind) =>
      createRestrictProviders.value[kind] ? [...createAllowedProviderIds.value[kind]] : []
    const result = await createCodexRelayKey(createName.value.trim(), {
      tokenLimit,
      usdLimit,
      period: createPeriod.value,
      allowedProviderIds: createAllowed('codex') as number[],
      allowedClaudeProviderIds: createAllowed('claude') as number[],
      allowedGeminiProviderIds: createAllowed('gemini').map(String),
      allowedImageProviderIds: createAllowed('gpt-image') as number[],
    })
    createModalOpen.value = false
    createdKey.value = result
    await loadKeys()
    showToast(t('auth.security.createSuccess'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.createFailed')), 'error')
  } finally {
    createBusy.value = false
  }
}

const handleCopyCreatedKey = async () => {
  if (!createdKey.value?.key) return
  try {
    await copyText(createdKey.value.key)
    showToast(t('auth.security.copied'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.errors.copyFailed')), 'error')
  }
}

const handleCopyExistingKey = async (id: string) => {
  keyBusyId.value = id
  try {
    const secret = await getCodexRelayKeySecret(id)
    await copyText(secret)
    showToast(t('auth.security.copied'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.copyFailed')), 'error')
  } finally {
    keyBusyId.value = ''
  }
}

const providerOptionsForKey = (key: CodexRelayKeyListItem, kind: RelayProviderKind): ProviderOptionView[] => {
  const knownIDs = new Set(providers.value[kind].map((p) => p.id))
  const unavailable = allowedIdsForKey(key, kind)
    .filter((id) => !knownIDs.has(id))
    .map((id) => ({ id, name: `#${id}`, enabled: false, unavailable: true }))
  return [...providers.value[kind], ...unavailable]
}

const openEditModal = (key: CodexRelayKeyListItem) => {
  editingKey.value = key
  editName.value = key.name
  editQuotaMode.value = (key.tokenLimit ?? 0) > 0 && (key.usdLimit || '0') === '0' ? 'token' : 'usd'
  editTokenLimit.value = String(key.tokenLimit ?? 0)
  editUsdLimit.value = key.usdLimit || '0'
  editPeriod.value = key.quotaPeriod || 'once'
  editAccess.value = {
    codex: { restricted: allowedIdsForKey(key, 'codex').length > 0, allowedProviderIds: [...allowedIdsForKey(key, 'codex')] },
    claude: { restricted: allowedIdsForKey(key, 'claude').length > 0, allowedProviderIds: [...allowedIdsForKey(key, 'claude')] },
    gemini: { restricted: allowedIdsForKey(key, 'gemini').length > 0, allowedProviderIds: [...allowedIdsForKey(key, 'gemini')] },
    'gpt-image': { restricted: allowedIdsForKey(key, 'gpt-image').length > 0, allowedProviderIds: [...allowedIdsForKey(key, 'gpt-image')] },
  }
}

const closeEditModal = () => {
  if (editBusy.value) return
  editingKey.value = null
}

const handleRefreshEditingQuota = async () => {
  const key = editingKey.value
  if (!key || quotaRefreshBusy.value) return
  quotaRefreshBusy.value = true
  try {
    const quota = await getCodexRelayKeyQuota(key.id)
    const idx = keys.value.findIndex((item) => item.id === key.id)
    if (idx >= 0) {
      keys.value[idx] = { ...keys.value[idx], quota }
      editingKey.value = keys.value[idx]
    }
    showToast(t('auth.security.quotaRefreshed'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.quotaRefreshFailed')), 'error')
  } finally {
    quotaRefreshBusy.value = false
  }
}

const handleResetEditingQuota = async () => {
  const key = editingKey.value
  if (!key || editBusy.value) return
  if (!window.confirm(t('auth.security.resetQuotaConfirm', { name: key.name }))) return
  editBusy.value = true
  try {
    await resetCodexRelayKeyQuota(key.id)
    await loadKeys()
    editingKey.value = keys.value.find((item) => item.id === key.id) ?? null
    showToast(t('auth.security.quotaReset'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.quotaResetFailed')), 'error')
  } finally {
    editBusy.value = false
  }
}

const handleSaveEditingKey = async () => {
  const key = editingKey.value
  if (!key || editBusy.value) return

  const trimmedName = editName.value.trim()
  if (!trimmedName) {
    showToast(t('auth.security.invalidKeyName'), 'error')
    return
  }

  let tokenLimit = 0
  let usdLimit = '0'
  if (editQuotaMode.value === 'token') {
    const tokenText = editTokenLimit.value.trim() || '0'
    tokenLimit = Number.parseInt(tokenText, 10)
    if (!/^\d+$/.test(tokenText) || !Number.isSafeInteger(tokenLimit) || tokenLimit < 0) {
      showToast(t('auth.security.invalidTokenLimit'), 'error')
      return
    }
  } else {
    usdLimit = editUsdLimit.value.trim() || '0'
    if (!/^\d+(\.\d{1,9})?$/.test(usdLimit)) {
      showToast(t('auth.security.invalidUsdLimit'), 'error')
      return
    }
  }

  if (!key.providerBinding) {
    for (const kind of providerKinds) {
      if (editAccess.value[kind].restricted && editAccess.value[kind].allowedProviderIds.length === 0) {
        showToast(t('auth.security.selectProviderRequired'), 'error')
        return
      }
    }
  }

  editBusy.value = true
  try {
    if (trimmedName !== key.name) {
      await updateCodexRelayKeyName(key.id, trimmedName)
    }
    await updateCodexRelayKeyQuota(key.id, {
      tokenLimit,
      usdLimit,
      period: editPeriod.value,
    })

    if (!key.providerBinding) {
      const updaters: Record<RelayProviderKind, (id: string, ids: ProviderID[]) => Promise<unknown>> = {
        codex: (id, ids) => updateCodexRelayKeyProviders(id, ids as number[]),
        claude: (id, ids) => updateCodexRelayKeyClaudeProviders(id, ids as number[]),
        gemini: (id, ids) => updateCodexRelayKeyGeminiProviders(id, ids.map(String)),
        'gpt-image': (id, ids) => updateCodexRelayKeyImageProviders(id, ids as number[]),
      }
      const sortedKey = (ids: ProviderID[]) => ids.map(String).sort().join(',')
      for (const kind of providerKinds) {
        const draft = editAccess.value[kind]
        const next = draft.restricted ? [...draft.allowedProviderIds] : []
        if (sortedKey(next) !== sortedKey(allowedIdsForKey(key, kind))) {
          await updaters[kind](key.id, next)
        }
      }
    }

    await loadKeys()
    editingKey.value = null
    showToast(t('common.save') + ' ✓', 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.errors.requestFailed')), 'error')
  } finally {
    editBusy.value = false
  }
}

const handleDeleteKey = async (key: CodexRelayKeyListItem) => {
  if (!window.confirm(t('auth.security.deleteConfirm', { name: key.name }))) return
  keyBusyId.value = key.id
  try {
    await deleteCodexRelayKey(key.id)
    if (createdKey.value?.id === key.id) createdKey.value = null
    if (editingKey.value?.id === key.id) editingKey.value = null
    await loadKeys()
    showToast(t('auth.security.deleteSuccess'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.deleteFailed')), 'error')
  } finally {
    keyBusyId.value = ''
  }
}

// Pricing handlers
const editPrice = (price: CodexRelayModelPrice) => {
  priceDraft.value = {
    model: price.model,
    input: price.input,
    cachedInput: price.cachedInput,
    output: price.output,
    reasoningOutput: price.reasoningOutput,
  }
}

const prefillUnpriced = (modelName: string) => {
  priceDraft.value = {
    model: modelName,
    input: '0',
    cachedInput: '0',
    output: '0',
    reasoningOutput: '0',
  }
}

const clearPriceDraft = () => {
  priceDraft.value = { model: '', input: '0', cachedInput: '0', output: '0', reasoningOutput: '0' }
}

const handleSavePrice = async () => {
  const draft = priceDraft.value
  const fields: Array<'input' | 'cachedInput' | 'output' | 'reasoningOutput'> = [
    'input',
    'cachedInput',
    'output',
    'reasoningOutput',
  ]
  if (!draft.model.trim() || !fields.every((field) => /^\d+(\.\d{1,9})?$/.test(draft[field] || ''))) {
    showToast(t('auth.security.invalidPrice'), 'error')
    return
  }
  priceBusyModel.value = draft.model
  try {
    await upsertCodexRelayModelPrice({ ...draft, model: draft.model.trim() })
    clearPriceDraft()
    await loadPrices()
    showToast(t('auth.security.priceSaved'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.priceSaveFailed')), 'error')
  } finally {
    priceBusyModel.value = ''
  }
}

const handleDeletePrice = async (price: CodexRelayModelPrice, restoreDefault = false) => {
  const confirmKey = restoreDefault ? 'auth.security.restorePriceConfirm' : 'auth.security.deletePriceConfirm'
  if (!window.confirm(t(confirmKey, { model: price.model }))) return
  priceBusyModel.value = price.model
  try {
    await deleteCodexRelayModelPrice(price.model, restoreDefault)
    if (priceDraft.value.model === price.model) clearPriceDraft()
    await loadPrices()
    showToast(t(restoreDefault ? 'auth.security.priceRestored' : 'auth.security.priceDeleted'), 'success')
  } catch (error) {
    showToast(extractErrorMessage(error, t('auth.security.priceDeleteFailed')), 'error')
  } finally {
    priceBusyModel.value = ''
  }
}

let initializedOnce = false
onMounted(async () => {
  initializedOnce = true
  await refreshAll()
})

onActivated(() => {
  if (!initializedOnce) return
  void loadKeys()
})

onDeactivated(() => {
  createdKey.value = null
})
</script>

<template>
  <div class="main-shell">
    <div class="keys-page">
      <!-- Header Toolbar -->
      <header class="keys-header">
        <div class="keys-title-group">
          <h1 class="page-title">{{ t('sidebar.apiKeys') }}</h1>
          <div class="seg-tabs" role="tablist">
            <button
              type="button"
              class="seg-tab"
              :class="{ active: activeTab === 'keys' }"
              @click="activeTab = 'keys'"
            >
              {{ t('auth.security.keysCardTitle') }}
              <span class="seg-count">{{ keys.length }}</span>
            </button>
            <button
              type="button"
              class="seg-tab"
              :class="{ active: activeTab === 'prices' }"
              @click="activeTab = 'prices'"
            >
              {{ t('auth.security.pricesTitle') }}
              <span v-if="unpricedModels.length > 0" class="seg-count warn">!{{ unpricedModels.length }}</span>
              <span v-else class="seg-count">{{ modelPrices.length }}</span>
            </button>
          </div>
        </div>

        <div class="keys-toolbar-right">
          <input
            v-if="activeTab === 'keys'"
            v-model="searchQuery"
            type="text"
            class="base-input search-input"
            :placeholder="t('auth.security.keyName') + ' / sk-...'"
          />
          <input
            v-else
            v-model="priceSearchQuery"
            type="text"
            class="base-input search-input"
            :placeholder="t('auth.security.modelName')"
          />
          <button
            type="button"
            class="ghost-icon"
            :class="{ rotating: keysLoading || pricesLoading }"
            :title="t('components.main.tabs.refresh')"
            @click="refreshAll"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">
              <path d="M21.5 2v6h-6M2.5 22v-6h6M2 11.5a10 10 0 0 1 18.8-4.3M22 12.5a10 10 0 0 1-18.8 4.2" />
            </svg>
          </button>
          <BaseButton v-if="activeTab === 'keys'" type="button" @click="openCreateModal">
            + {{ t('auth.security.create') }}
          </BaseButton>
        </div>
      </header>

      <!-- Tab 1: API Keys High-Density Table -->
      <section v-if="activeTab === 'keys'" class="mac-panel table-panel">
        <div v-if="keysLoading && keys.length === 0" class="empty-box">
          {{ t('auth.security.loadingKeys') }}
        </div>
        <div v-else-if="filteredKeys.length === 0" class="empty-box">
          {{ t('auth.security.empty') }}
        </div>
        <div v-else class="table-scroll">
          <table class="compact-table">
            <thead>
              <tr>
                <th>{{ t('auth.security.keyName') }}</th>
                <th>Key</th>
                <th>{{ t('auth.security.usdUsage') }} / {{ t('auth.security.tokenUsage') }}</th>
                <th>{{ t('auth.security.period') }}</th>
                <th>{{ t('auth.security.providerAccess') }}</th>
                <th>Created</th>
                <th class="col-right">Actions</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="key in filteredKeys" :key="key.id">
                <td>
                  <div class="key-name-cell">
                    <span class="key-name-text">{{ key.name }}</span>
                    <span v-if="key.providerBinding" class="mini-pill dedicated">专属</span>
                    <span v-if="key.quota?.blocked" class="mini-pill blocked">{{ t('auth.security.quotaBlocked') }}</span>
                  </div>
                </td>
                <td>
                  <code class="masked-code">{{ key.maskedKey }}</code>
                </td>
                <td class="mono-num">
                  <span v-if="(key.tokenLimit ?? 0) > 0 && (key.usdLimit || '0') === '0'">
                    {{ (key.quota?.tokenUsed ?? 0).toLocaleString() }} / {{ key.tokenLimit?.toLocaleString() }} tok
                  </span>
                  <span v-else>
                    ${{ key.quota?.usdUsed ?? '0' }} / {{ key.usdLimit === '0' ? t('auth.security.unlimited') : `$${key.usdLimit}` }}
                  </span>
                </td>
                <td>
                  <span class="period-text">{{ periodLabel(key.quotaPeriod) }}</span>
                </td>
                <td>
                  <div class="scope-pills">
                    <span v-for="sc in compactScopesForKey(key)" :key="sc" class="scope-pill">{{ sc }}</span>
                  </div>
                </td>
                <td class="mono-num muted-col">{{ formatDateTime(key.createdAt) }}</td>
                <td class="col-right">
                  <div class="row-actions">
                    <button
                      type="button"
                      class="mini-btn"
                      :disabled="keyBusyId === key.id"
                      @click="handleCopyExistingKey(key.id)"
                    >
                      {{ t('auth.security.copy') }}
                    </button>
                    <button
                      type="button"
                      class="mini-btn"
                      :disabled="keyBusyId === key.id"
                      @click="openEditModal(key)"
                    >
                      配置
                    </button>
                    <button
                      type="button"
                      class="mini-btn danger"
                      :disabled="keyBusyId === key.id"
                      @click="handleDeleteKey(key)"
                    >
                      ✕
                    </button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <!-- Tab 2: Model Pricing Compact Console -->
      <section v-else class="prices-section">
        <div v-if="unpricedModels.length > 0" class="unpriced-bar">
          <span class="unpriced-label">{{ t('auth.security.unpricedWarning', { count: unpricedModels.length }) }}</span>
          <button
            v-for="m in unpricedModels"
            :key="m.model"
            type="button"
            class="unpriced-chip"
            @click="prefillUnpriced(m.model)"
          >
            + {{ m.model }}
          </button>
        </div>

        <div class="mac-panel price-upsert-bar">
          <input v-model="priceDraft.model" class="base-input mono-input" :placeholder="t('auth.security.modelName')" />
          <input v-model="priceDraft.input" class="base-input mono-input" inputmode="decimal" :placeholder="t('auth.security.inputPrice')" />
          <input v-model="priceDraft.cachedInput" class="base-input mono-input" inputmode="decimal" :placeholder="t('auth.security.cachedInputPrice')" />
          <input v-model="priceDraft.output" class="base-input mono-input" inputmode="decimal" :placeholder="t('auth.security.outputPrice')" />
          <input v-model="priceDraft.reasoningOutput" class="base-input mono-input" inputmode="decimal" :placeholder="t('auth.security.reasoningPrice')" />
          <div class="price-upsert-actions">
            <BaseButton type="button" :disabled="pricesLoading" @click="handleSavePrice">
              {{ t('auth.security.savePrice') }}
            </BaseButton>
            <BaseButton v-if="priceDraft.model" variant="outline" type="button" @click="clearPriceDraft">
              {{ t('common.cancel') }}
            </BaseButton>
          </div>
        </div>

        <div class="mac-panel table-panel">
          <div v-if="pricesLoading && modelPrices.length === 0" class="empty-box">
            {{ t('auth.security.loadingPrices') }}
          </div>
          <div v-else-if="filteredPrices.length === 0" class="empty-box">
            {{ t('auth.security.emptyPrices') }}
          </div>
          <div v-else class="table-scroll">
            <table class="compact-table">
              <thead>
                <tr>
                  <th>{{ t('auth.security.modelName') }}</th>
                  <th>Source</th>
                  <th>{{ t('auth.security.inputShort') }} ($/1M)</th>
                  <th>{{ t('auth.security.cachedShort') }} ($/1M)</th>
                  <th>{{ t('auth.security.outputShort') }} ($/1M)</th>
                  <th>{{ t('auth.security.reasoningShort') }} ($/1M)</th>
                  <th class="col-right">Actions</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="price in filteredPrices" :key="price.model">
                  <td><code class="masked-code">{{ price.model }}</code></td>
                  <td>
                    <span class="scope-pill" :class="{ custom: price.source === 'custom' }">
                      {{ t(price.source === 'custom' ? 'auth.security.priceSourceCustom' : 'auth.security.priceSourceBuiltin') }}
                    </span>
                  </td>
                  <td class="mono-num">{{ price.input }}</td>
                  <td class="mono-num">{{ price.cachedInput }}</td>
                  <td class="mono-num">{{ price.output }}</td>
                  <td class="mono-num">{{ price.reasoningOutput }}</td>
                  <td class="col-right">
                    <div class="row-actions">
                      <button type="button" class="mini-btn" @click="editPrice(price)">
                        {{ t('auth.security.editPrice') }}
                      </button>
                      <button
                        v-if="price.source === 'custom' && price.canRestoreDefault"
                        type="button"
                        class="mini-btn"
                        :disabled="priceBusyModel === price.model"
                        @click="handleDeletePrice(price, true)"
                      >
                        {{ t('auth.security.restorePrice') }}
                      </button>
                      <button
                        v-if="price.source === 'custom' && !price.canRestoreDefault"
                        type="button"
                        class="mini-btn danger"
                        :disabled="priceBusyModel === price.model"
                        @click="handleDeletePrice(price, false)"
                      >
                        ✕
                      </button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>
    </div>

    <!-- Create Key Modal -->
    <BaseModal :open="createModalOpen" :title="t('auth.security.create')" @close="createModalOpen = false">
      <form id="create-key-form" class="compact-modal-form" @submit.prevent="handleCreateKey">
        <label class="form-field">
          <span>{{ t('auth.security.createLabel') }}</span>
          <input
            v-model="createName"
            class="base-input"
            type="text"
            maxlength="128"
            :placeholder="t('auth.security.createPlaceholder')"
            required
          />
        </label>

        <div class="grid-3">
          <div class="form-field">
            <span>{{ t('auth.security.quotaType') }}</span>
            <select v-model="createQuotaMode" class="mac-select w-full">
              <option value="usd">{{ t('auth.security.quotaTypeUsd') }} ($)</option>
              <option value="token">{{ t('auth.security.quotaTypeToken') }}</option>
            </select>
          </div>
          <label v-if="createQuotaMode === 'usd'" class="form-field">
            <span>{{ t('auth.security.usdLimit') }} (0={{ t('auth.security.unlimited') }})</span>
            <input v-model="createUsdLimit" class="base-input mono-input" inputmode="decimal" />
          </label>
          <label v-else class="form-field">
            <span>{{ t('auth.security.tokenLimit') }} (0={{ t('auth.security.unlimited') }})</span>
            <input v-model="createTokenLimit" class="base-input mono-input" type="number" min="0" step="1" />
          </label>
          <label class="form-field">
            <span>{{ t('auth.security.period') }}</span>
            <select v-model="createPeriod" class="mac-select w-full">
              <option value="once">{{ t('auth.security.periodOnce') }}</option>
              <option value="daily">{{ t('auth.security.periodDaily') }}</option>
              <option value="weekly">{{ t('auth.security.periodWeekly') }}</option>
              <option value="monthly">{{ t('auth.security.periodMonthly') }}</option>
            </select>
          </label>
        </div>

        <div class="scope-box">
          <div v-for="kind in providerKinds" :key="kind" class="scope-kind-row">
            <div class="scope-kind-head">
              <label class="checkbox-inline">
                <input
                  v-model="createRestrictProviders[kind]"
                  type="checkbox"
                  :disabled="providersLoading || providers[kind].length === 0"
                />
                <span>{{ t(providerKindText[kind].restrict) }}</span>
              </label>
              <span class="scope-state">
                {{ createRestrictProviders[kind] ? t('auth.security.selectedProviders') : t('auth.security.allProviders') }}
              </span>
            </div>
            <div v-if="createRestrictProviders[kind]" class="provider-check-grid">
              <label v-for="p in providers[kind]" :key="p.id" class="provider-check-chip">
                <input v-model="createAllowedProviderIds[kind]" type="checkbox" :value="p.id" />
                <span>{{ p.name }}</span>
              </label>
            </div>
          </div>
        </div>
      </form>
      <template #footer>
        <BaseButton variant="outline" type="button" @click="createModalOpen = false">
          {{ t('common.cancel') }}
        </BaseButton>
        <BaseButton type="submit" form="create-key-form" :disabled="createBusy">
          {{ createBusy ? t('auth.security.creating') : t('auth.security.create') }}
        </BaseButton>
      </template>
    </BaseModal>

    <!-- One-Time Newly Created Secret Modal -->
    <BaseModal :open="!!createdKey" :title="t('auth.security.oneTimeTitle')" variant="confirm" @close="closeCreatedModal">
      <div v-if="createdKey" class="secret-modal-body">
        <p class="secret-desc">{{ t('auth.security.oneTimeDescription') }}</p>
        <code class="secret-code-box">{{ createdKey.key }}</code>
      </div>
      <template #footer>
        <BaseButton variant="outline" type="button" @click="closeCreatedModal">
          {{ t('update.close') }}
        </BaseButton>
        <BaseButton type="button" @click="handleCopyCreatedKey">
          {{ t('auth.security.copy') }}
        </BaseButton>
      </template>
    </BaseModal>

    <!-- Edit Existing Key Quota & Scope Modal -->
    <BaseModal
      :open="!!editingKey"
      :title="editingKey ? `${t('auth.security.keyName')}: ${editingKey.name}` : ''"
      @close="closeEditModal"
    >
      <form v-if="editingKey" id="edit-key-form" class="compact-modal-form" @submit.prevent="handleSaveEditingKey">
        <label class="form-field">
          <span>{{ t('auth.security.keyName') }}</span>
          <input v-model="editName" class="base-input" type="text" maxlength="128" required />
        </label>

        <div class="usage-summary-strip">
          <span v-if="editQuotaMode === 'token'">
            {{ t('auth.security.tokenUsage') }}: <b>{{ (editingKey.quota?.tokenUsed ?? 0).toLocaleString() }}</b>
          </span>
          <span v-else>
            {{ t('auth.security.usdUsage') }}: <b>${{ editingKey.quota?.usdUsed ?? '0' }}</b>
          </span>
          <span v-if="editingKey.quota?.resetAt" class="muted-col">
            {{ t('auth.security.nextReset') }}: {{ formatDateTime(editingKey.quota.resetAt) }}
          </span>
          <div class="usage-strip-btns">
            <button type="button" class="mini-btn" :disabled="quotaRefreshBusy" @click="handleRefreshEditingQuota">
              {{ quotaRefreshBusy ? '...' : t('auth.security.refreshQuota') }}
            </button>
            <button type="button" class="mini-btn" :disabled="editBusy" @click="handleResetEditingQuota">
              {{ t('auth.security.resetQuota') }}
            </button>
          </div>
        </div>

        <div class="grid-3">
          <div class="form-field">
            <span>{{ t('auth.security.quotaType') }}</span>
            <select v-model="editQuotaMode" class="mac-select w-full">
              <option value="usd">{{ t('auth.security.quotaTypeUsd') }} ($)</option>
              <option value="token">{{ t('auth.security.quotaTypeToken') }}</option>
            </select>
          </div>
          <label v-if="editQuotaMode === 'usd'" class="form-field">
            <span>{{ t('auth.security.usdLimit') }}</span>
            <input v-model="editUsdLimit" class="base-input mono-input" inputmode="decimal" />
          </label>
          <label v-else class="form-field">
            <span>{{ t('auth.security.tokenLimit') }}</span>
            <input v-model="editTokenLimit" class="base-input mono-input" type="number" min="0" step="1" />
          </label>
          <label class="form-field">
            <span>{{ t('auth.security.period') }}</span>
            <select v-model="editPeriod" class="mac-select w-full">
              <option value="once">{{ t('auth.security.periodOnce') }}</option>
              <option value="daily">{{ t('auth.security.periodDaily') }}</option>
              <option value="weekly">{{ t('auth.security.periodWeekly') }}</option>
              <option value="monthly">{{ t('auth.security.periodMonthly') }}</option>
            </select>
          </label>
        </div>

        <div v-if="editingKey.providerBinding" class="dedicated-notice">
          {{ dedicatedScopeText(editingKey) }} · {{ t('auth.security.dedicatedScopeHint') }}
        </div>
        <div v-else class="scope-box">
          <div v-for="kind in providerKinds" :key="kind" class="scope-kind-row">
            <div class="scope-kind-head">
              <label class="checkbox-inline">
                <input v-model="editAccess[kind].restricted" type="checkbox" />
                <span>{{ t(providerKindText[kind].restrict) }}</span>
              </label>
              <span class="scope-state">
                {{ editAccess[kind].restricted ? t('auth.security.selectedProviders') : t('auth.security.allProviders') }}
              </span>
            </div>
            <div v-if="editAccess[kind].restricted" class="provider-check-grid">
              <label v-for="p in providerOptionsForKey(editingKey, kind)" :key="p.id" class="provider-check-chip">
                <input v-model="editAccess[kind].allowedProviderIds" type="checkbox" :value="p.id" />
                <span>{{ p.name }}</span>
              </label>
            </div>
          </div>
        </div>
      </form>
      <template #footer>
        <BaseButton variant="outline" type="button" @click="closeEditModal">
          {{ t('common.cancel') }}
        </BaseButton>
        <BaseButton type="submit" form="edit-key-form" :disabled="editBusy">
          {{ editBusy ? t('common.saving') : t('common.save') }}
        </BaseButton>
      </template>
    </BaseModal>
  </div>
</template>

<style scoped>
.keys-page {
  width: 100%;
  max-width: var(--page-max-width);
  margin: 0 auto;
  padding: var(--page-padding-y) var(--page-padding-x) 28px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  box-sizing: border-box;
}

.keys-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.keys-title-group {
  display: flex;
  align-items: center;
  gap: 14px;
  flex-wrap: wrap;
}

.page-title {
  margin: 0;
  font-size: 18px;
  font-weight: 600;
  color: var(--mac-text);
}

.seg-tabs {
  display: inline-flex;
  padding: 2px;
  border-radius: 8px;
  background: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
  gap: 2px;
}

.seg-tab {
  height: 26px;
  padding: 0 10px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--mac-text-secondary);
  font-size: 13px;
  font-weight: 500;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
}

.seg-tab.active {
  background: var(--mac-surface);
  color: var(--mac-text);
  font-weight: 600;
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.08);
}

.seg-count {
  font-family: var(--font-mono);
  font-size: 11px;
  padding: 0 5px;
  border-radius: 999px;
  background: rgba(148, 163, 184, 0.16);
}

.seg-count.warn {
  background: rgba(245, 158, 11, 0.2);
  color: #d97706;
  font-weight: 700;
}

html.dark .seg-count.warn {
  color: #fbbf24;
}

.keys-toolbar-right {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.search-input {
  width: 210px;
}

.table-panel {
  overflow: hidden;
}

.table-scroll {
  overflow-x: auto;
}

.compact-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 13px;
}

.compact-table th,
.compact-table td {
  padding: 8px 12px;
  border-bottom: 1px solid var(--mac-divider);
  text-align: left;
  vertical-align: middle;
  white-space: nowrap;
}

.compact-table th {
  font-size: 12px;
  font-weight: 600;
  color: var(--mac-text-secondary);
  background: var(--mac-surface-strong);
}

.compact-table tbody tr:last-child td {
  border-bottom: none;
}

.compact-table tbody tr:hover {
  background: var(--mac-surface-hover);
}

.col-right {
  text-align: right !important;
}

.key-name-cell {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.key-name-text {
  font-weight: 600;
  color: var(--mac-text);
}

.mini-pill {
  font-size: 11px;
  font-weight: 600;
  padding: 1px 6px;
  border-radius: 5px;
}

.mini-pill.dedicated {
  background: rgba(10, 132, 255, 0.14);
  color: var(--mac-accent);
}

.mini-pill.blocked {
  background: rgba(239, 68, 68, 0.14);
  color: #ef4444;
}

.masked-code {
  font-family: var(--font-mono);
  font-size: 12px;
  padding: 2px 6px;
  border-radius: 5px;
  background: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
}

.mono-num {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
}

.muted-col {
  color: var(--mac-text-secondary);
  font-size: 12px;
}

.scope-pills {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}

.scope-pill {
  font-size: 12px;
  padding: 1px 7px;
  border-radius: 5px;
  background: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
  color: var(--mac-text-secondary);
}

.scope-pill.custom {
  color: var(--mac-accent);
  border-color: color-mix(in srgb, var(--mac-accent) 35%, transparent);
}

.row-actions {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}

.mini-btn {
  height: 26px;
  padding: 0 9px;
  border-radius: 6px;
  border: 1px solid var(--mac-border);
  background: var(--mac-surface-strong);
  color: var(--mac-text);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: border-color 0.15s ease, background 0.15s ease;
}

.mini-btn:hover:not(:disabled) {
  border-color: var(--mac-accent);
}

.mini-btn.danger {
  color: #ef4444;
}

.mini-btn.danger:hover:not(:disabled) {
  border-color: #ef4444;
  background: rgba(239, 68, 68, 0.08);
}

.empty-box {
  padding: 28px 16px;
  text-align: center;
  color: var(--mac-text-secondary);
  font-size: 13px;
}

/* Prices section */
.prices-section {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.unpriced-bar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  padding: 8px 12px;
  border-radius: 8px;
  border: 1px solid rgba(245, 158, 11, 0.35);
  background: rgba(245, 158, 11, 0.08);
  font-size: 12px;
}

.unpriced-label {
  color: #d97706;
  font-weight: 600;
}

html.dark .unpriced-label {
  color: #fbbf24;
}

.unpriced-chip {
  height: 24px;
  padding: 0 8px;
  border-radius: 5px;
  border: 1px solid rgba(245, 158, 11, 0.4);
  background: var(--mac-surface);
  color: var(--mac-text);
  font-family: var(--font-mono);
  font-size: 12px;
  cursor: pointer;
}

.price-upsert-bar {
  padding: 10px 12px;
  display: grid;
  grid-template-columns: 1.5fr repeat(4, 1fr) auto;
  gap: 8px;
  align-items: center;
}

.price-upsert-actions {
  display: inline-flex;
  gap: 6px;
}

.mono-input {
  font-family: var(--font-mono);
}

/* Modal internals */
.compact-modal-form {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.grid-3 {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
}

.scope-box {
  border: 1px solid var(--mac-border);
  border-radius: 8px;
  divide-y: 1px solid var(--mac-divider);
  overflow: hidden;
}

.scope-kind-row {
  padding: 8px 12px;
  border-bottom: 1px solid var(--mac-divider);
}

.scope-kind-row:last-child {
  border-bottom: none;
}

.scope-kind-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 13px;
}

.checkbox-inline {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
  font-weight: 500;
}

.scope-state {
  font-size: 12px;
  color: var(--mac-text-secondary);
}

.provider-check-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 8px;
}

.provider-check-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 3px 8px;
  border-radius: 6px;
  border: 1px solid var(--mac-border);
  background: var(--mac-surface-strong);
  font-size: 12px;
  cursor: pointer;
}

.usage-summary-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  padding: 8px 10px;
  border-radius: 7px;
  background: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
  font-size: 12px;
}

.usage-strip-btns {
  display: inline-flex;
  gap: 6px;
}

.dedicated-notice {
  padding: 8px 10px;
  border-radius: 7px;
  background: rgba(10, 132, 255, 0.08);
  border: 1px solid rgba(10, 132, 255, 0.2);
  font-size: 12px;
  color: var(--mac-text);
}

.secret-modal-body {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.secret-desc {
  margin: 0;
  font-size: 13px;
  color: var(--mac-text-secondary);
}

.secret-code-box {
  display: block;
  padding: 10px 12px;
  border-radius: 7px;
  background: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
  font-family: var(--font-mono);
  font-size: 13px;
  word-break: break-all;
  user-select: all;
}

@media (max-width: 860px) {
  .price-upsert-bar {
    grid-template-columns: 1fr 1fr;
  }
  .grid-3 {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 680px) {
  .keys-toolbar-right {
    width: 100%;
  }
  .search-input {
    flex: 1;
    width: auto;
    min-width: 0;
  }
  .price-upsert-bar {
    grid-template-columns: 1fr;
  }
  .compact-table th,
  .compact-table td {
    padding: 7px 9px;
  }
}
</style>
