<script setup lang="ts">
import { computed, ref, watch, onMounted, onUnmounted, onActivated, onDeactivated } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AutomationCard } from '../../data/cards'
import {
  newAPIAccountReady,
  newAPIAccountAmount,
  newAPIStates,
  newAPIAmount,
  getProviderInfo,
  infoAmount,
  infoUnlimited,
  infoScope,
  infoRemaining,
  infoRate,
  type ProviderInfo,
  type ProviderInfoRef,
} from '../../services/providerInfo'
import NewApiInfoDetails from './NewApiInfoDetails.vue'
import ProviderInfoDetails from './ProviderInfoDetails.vue'
import CLIProxyInfoDetails from './CLIProxyInfoDetails.vue'
import DeepSeekInfoDetails from './DeepSeekInfoDetails.vue'

const props = defineProps<{
  card: AutomationCard
  providerRef: ProviderInfoRef
  revision: number
  theme: string
}>()

const { t } = useI18n()
const data = ref<ProviderInfo | null>(null)
const busy = ref(false)
const failed = ref(false)
const open = ref(false)
let generation = 0
let active = true
let timer: number | undefined

const identity = computed(() =>
  JSON.stringify([props.providerRef, props.card.apiUrl, props.card.apiKey, props.card.upstreamInfo]),
)
const remaining = computed(() => infoRemaining(data.value?.usage))
const amount = computed(() =>
  infoUnlimited(data.value?.usage)
    ? t('upstreamInfo.unlimited')
    : infoAmount(remaining.value, data.value?.usage?.unit || data.value?.usage?.quota?.unit),
)
const isNewAPI = computed(() => props.card.upstreamInfo?.type === 'newapi')
const isCLIProxyAPI = computed(() => props.card.upstreamInfo?.type === 'cliproxyapi')
const isDeepSeek = computed(() => props.card.upstreamInfo?.type === 'deepseek')

const states = computed(() => {
  if (!data.value) return []
  if (isDeepSeek.value) return data.value.balanceState ? [data.value.balanceState] : []
  if (isCLIProxyAPI.value) return data.value.modelsState ? [data.value.modelsState] : []
  return isNewAPI.value
    ? newAPIStates(data.value).map((part) => part.state)
    : [data.value.usageState, data.value.billingState]
})

async function refresh(force = false) {
  if (!active || document.hidden || busy.value || !props.providerRef.id) return
  const run = ++generation
  busy.value = true
  failed.value = false
  try {
    const result = await getProviderInfo({ ...props.providerRef }, force)
    if (generation === run) data.value = result
  } catch {
    if (generation === run) {
      failed.value = true
      if (data.value?.accountState) {
        data.value = { ...data.value, account: undefined, accountState: { status: 'network', stale: false } }
      }
    }
  } finally {
    if (generation === run) busy.value = false
  }
}

function start() {
  if (!active || document.hidden) return
  if (timer != null) window.clearInterval(timer)
  void refresh()
  timer = window.setInterval(() => void refresh(), 300000)
}

function stop() {
  if (timer != null) window.clearInterval(timer)
  timer = undefined
}

function visibility() {
  if (document.hidden) stop()
  else start()
}

watch(identity, () => {
  generation++
  data.value = null
  busy.value = false
  failed.value = false
  open.value = false
  void refresh()
})

watch(
  () => props.revision,
  () => {
    generation++
    busy.value = false
    void refresh()
  },
)

onMounted(() => {
  document.addEventListener('visibilitychange', visibility)
  start()
})
onActivated(() => {
  active = true
  start()
})
onDeactivated(() => {
  active = false
  open.value = false
  stop()
})
onUnmounted(() => {
  active = false
  generation++
  stop()
  document.removeEventListener('visibilitychange', visibility)
})

defineExpose({
  openDetails: () => {
    open.value = true
  },
  refresh: () => refresh(true),
})
</script>

<template>
  <span class="upstream-inline" draggable="false" @click.stop @mousedown.stop @dragstart.stop.prevent>
    <template v-if="isCLIProxyAPI">
      <span>{{ t('upstreamInfo.availableModels') }} <strong>{{ data?.models ? data.models.data.length : '—' }}</strong></span>
    </template>
    <template v-else-if="isDeepSeek">
      <template v-if="data?.balance?.balance_infos?.length">
        <span v-for="row in data.balance.balance_infos" :key="row.currency">
          {{ t('upstreamInfo.wallet') }}
          <strong :class="{ exhausted: !data.balance.is_available }">{{ row.total_balance }} {{ row.currency }}</strong>
        </span>
      </template>
      <span v-else>{{ t('upstreamInfo.wallet') }} <strong>—</strong></span>
    </template>
    <template v-else-if="isNewAPI && (data?.key || newAPIAccountReady(data))">
      <span v-if="newAPIAccountReady(data)">
        {{ t('upstreamInfo.wallet') }}
        <strong :class="{ exhausted: data?.account?.quota != null && data.account.quota <= 0 }">
          {{ newAPIAccountAmount(data, t('upstreamInfo.rawUnit')) }}
        </strong>
      </span>
      <span v-if="data?.key">
        · {{ t('upstreamInfo.keyQuota') }}
        <strong :class="{ exhausted: !data.key.unlimited_quota && data.key.total_available != null && data.key.total_available <= 0 }">
          {{ data.key.unlimited_quota ? t('upstreamInfo.unlimited') : newAPIAmount(data, 'remaining', t('upstreamInfo.rawUnit')) }}
        </strong>
      </span>
    </template>
    <template v-else-if="!isNewAPI && (data?.usage || data?.billing)">
      <span>
        {{ t(`upstreamInfo.${infoScope(data?.usage)}`) }}
        <strong :class="{ exhausted: remaining != null && !infoUnlimited(data?.usage) && remaining <= 0 }">{{ amount }}</strong>
      </span>
      <span>· {{ t('upstreamInfo.effectiveRate') }} <strong>{{ infoRate(data?.billing?.effective_rate_multiplier) }}</strong></span>
    </template>
    <span v-else-if="busy && !data">{{ t('upstreamInfo.loading') }}</span>
    <span v-else-if="failed" class="exhausted">{{ t('upstreamInfo.fetchFailed') }}</span>

    <button type="button" class="inline-link" :disabled="busy" @click="refresh(true)">↻</button>
    <button type="button" class="inline-link" @click="open = true">{{ t('upstreamInfo.details') }}</button>

    <NewApiInfoDetails v-if="isNewAPI" :open="open" :name="card.name" :data="data" :busy="busy" :failed="failed" @close="open = false" @refresh="refresh(true)" />
    <CLIProxyInfoDetails v-else-if="isCLIProxyAPI" :open="open" :name="card.name" :data="data" :busy="busy" :failed="failed" @close="open = false" @refresh="refresh(true)" />
    <DeepSeekInfoDetails v-else-if="isDeepSeek" :open="open" :name="card.name" :data="data" :busy="busy" :failed="failed" @close="open = false" @refresh="refresh(true)" />
    <ProviderInfoDetails v-else :open="open" :name="card.name" :data="data" :busy="busy" :failed="failed" :theme="theme" @close="open = false" @refresh="refresh(true)" />
  </span>
</template>

<style scoped>
.upstream-inline {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
  font-size: 12px;
  color: var(--mac-text-secondary);
}

.upstream-inline strong {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
  color: var(--mac-text);
  font-weight: 600;
}

.exhausted {
  color: #ef4444 !important;
}

.inline-link {
  border: none;
  background: transparent;
  color: var(--mac-accent);
  padding: 0 2px;
  margin: 0;
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
}

.inline-link:hover:not(:disabled) {
  text-decoration: underline;
}

.inline-link:disabled {
  opacity: 0.5;
  cursor: wait;
}
</style>
