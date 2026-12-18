<script setup lang="ts">
import InfoTip from '../common/InfoTip.vue'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { newAPIAccountReady, newAPIAccountAmount, newAPIStates, newAPIAmount, testProviderInfo, infoAmount, infoUnlimited, infoRemaining, type ProviderInfoDraft, type ProviderInfo } from '../../services/providerInfo'
const props = defineProps<{ form: ProviderInfoDraft; open: boolean }>()
const { t } = useI18n()
const serviceHint = computed(() => {
  const type = props.form.upstreamInfo?.type
  const scope = type === 'cliproxyapi' ? t('upstreamInfo.cliproxyScope')
    : type === 'deepseek' ? t('upstreamInfo.deepseekScope') : ''
  return [t('upstreamInfo.settingsHint'), scope].filter(Boolean).join(' ')
})
const busy = ref(false)
const result = ref<ProviderInfo | null>(null)
const failed = ref(false)
let generation = 0
watch(() => [props.open, props.form.apiUrl, props.form.apiKey, props.form.upstreamInfo?.type, props.form.upstreamInfo?.baseUrl, props.form.upstreamInfo?.accountToken, props.form.upstreamInfo?.accountUserId], () => {
  generation++; result.value = null; failed.value = false; busy.value = false
})
function selectType(event: Event) {
  const selected = (event.target as HTMLSelectElement).value
  const type = selected === 'sub2api' || selected === 'newapi' || selected === 'cliproxyapi' || selected === 'deepseek' ? selected : ''
  props.form.upstreamInfo = { ...props.form.upstreamInfo, type, baseUrl: props.form.upstreamInfo?.baseUrl || '' }
}
async function test() {
  if (busy.value) return
  const run = ++generation
  busy.value = true; failed.value = false; result.value = null
  try {
    const data = await testProviderInfo({ apiUrl: props.form.apiUrl, apiKey: props.form.apiKey, upstreamInfo: { ...props.form.upstreamInfo! } })
    if (run === generation) result.value = data
  } catch { if (run === generation) failed.value = true }
  finally { if (run === generation) busy.value = false }
}
</script>
<template>
  <fieldset class="info-settings" :aria-label="t('upstreamInfo.title')">
    <div class="form-field">
      <span><label for="provider-type">{{ t('upstreamInfo.service') }}</label> <InfoTip :text="serviceHint" /></span>
      <select id="provider-type" :value="form.upstreamInfo?.type || ''" @change="selectType">
        <option value="">{{ t('upstreamInfo.off') }}</option><option value="sub2api">sub2api</option><option value="newapi">New API</option><option value="cliproxyapi">CLIProxyAPI</option><option value="deepseek">DeepSeek</option>
      </select>
    </div>
    <template v-if="form.upstreamInfo?.type">
      <div class="form-field">
        <span><label for="provider-baseUrl">{{ t('upstreamInfo.baseUrl') }}</label> <InfoTip :text="t('upstreamInfo.baseHint')" /></span>
        <input id="provider-baseUrl" v-model="form.upstreamInfo.baseUrl" type="url" placeholder="https://example.com" />
      </div>
      <template v-if="form.upstreamInfo.type === 'newapi'">
        <div class="form-field">
          <span><label for="provider-accountToken">{{ t('upstreamInfo.accountToken') }}</label> <InfoTip :text="t('upstreamInfo.accountTokenHint')" /></span>
          <input id="provider-accountToken" v-model="form.upstreamInfo.accountToken" type="password" autocomplete="off" :spellcheck="false" :placeholder="t('upstreamInfo.accountTokenPlaceholder')" />
        </div>
        <div v-if="form.upstreamInfo.accountToken?.trim()" class="form-field">
          <span><label for="provider-accountUserId">{{ t('upstreamInfo.accountUserId') }}</label> <InfoTip :text="t('upstreamInfo.accountUserIdHint')" /></span>
          <input id="provider-accountUserId" v-model="form.upstreamInfo.accountUserId" type="text" inputmode="numeric" autocomplete="off" :placeholder="t('upstreamInfo.accountUserIdPlaceholder')" />
        </div>
      </template>
      <button type="button" class="info-button" :disabled="busy || (!form.apiKey.trim() && !(form.upstreamInfo.type === 'newapi' && form.upstreamInfo.accountToken?.trim())) || !form.apiUrl.trim()" @click="test">{{ t(busy ? 'upstreamInfo.loading' : 'upstreamInfo.test') }}</button>
      <div aria-live="polite" class="test-result">
        <p v-if="failed">{{ t('upstreamInfo.testFailed') }}</p>
        <template v-if="result?.platform === 'newapi'">
          <p v-for="part in newAPIStates(result)" :key="part.label">{{ t(`upstreamInfo.${part.label}`) }}: {{ t(`upstreamInfo.status.${part.state.status}`) }}<span v-if="part.state.stale"> · {{ t('upstreamInfo.stale') }}</span></p>
          <p v-if="newAPIAccountReady(result)">{{ t('upstreamInfo.wallet') }}: {{ newAPIAccountAmount(result, t('upstreamInfo.rawUnit')) }}</p>
          <p v-else-if="result.accountState">{{ t('upstreamInfo.accountFallback') }}</p>
          <p v-if="result.key">{{ t('upstreamInfo.keyQuota') }}: {{ result.key.unlimited_quota ? t('upstreamInfo.unlimited') : newAPIAmount(result, 'remaining', t('upstreamInfo.rawUnit')) }}</p>
        </template>
        <template v-else-if="result?.platform === 'cliproxyapi'">
          <p v-if="result.modelsState">{{ t('upstreamInfo.availableModels') }}: {{ t(`upstreamInfo.status.${result.modelsState.status}`) }}<span v-if="result.modelsState.stale"> · {{ t('upstreamInfo.stale') }}</span><span v-if="result.models"> · {{ result.models.data.length }}</span></p>
        </template>
        <template v-else-if="result?.platform === 'deepseek'">
          <p v-if="result.balanceState">{{ t('upstreamInfo.wallet') }}: {{ t(`upstreamInfo.status.${result.balanceState.status}`) }}<span v-if="result.balanceState.stale"> · {{ t('upstreamInfo.stale') }}</span></p>
          <template v-if="result.balance">
            <p>{{ t('upstreamInfo.balanceAvailability') }}: {{ t(result.balance.is_available ? 'upstreamInfo.balanceAvailable' : 'upstreamInfo.balanceInsufficient') }}</p>
            <p v-for="row in result.balance.balance_infos" :key="row.currency">{{ t('upstreamInfo.wallet') }}: {{ row.total_balance }} {{ row.currency }}</p>
            <p v-if="!result.balance.balance_infos.length">{{ t('upstreamInfo.noData') }}</p>
          </template>
        </template>
        <template v-else-if="result">
          <p>{{ t('upstreamInfo.usage') }}: {{ t(`upstreamInfo.status.${result.usageState.status}`) }}<span v-if="result.usage"> · {{ t('upstreamInfo.remaining') }} {{ infoUnlimited(result.usage) ? t('upstreamInfo.unlimited') : infoAmount(infoRemaining(result.usage), result.usage.unit || result.usage.quota?.unit) }}</span></p>
          <p>{{ t('upstreamInfo.billing') }}: {{ t(`upstreamInfo.status.${result.billingState.status}`) }}</p>
        </template>
      </div>
    </template>
  </fieldset>
</template>
<style scoped>
.info-settings {
  border: 0;
  padding: 4px 0;
  margin: 0;
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(240px, 100%), 1fr));
  gap: 8px 12px;
  min-width: 0;
}
.form-field > span { display: flex; align-items: center; gap: 4px; }
input, select { min-width: 0; width: 100%; }
.info-button {
  align-self: end;
  justify-self: start;
  background: var(--mac-surface-strong);
  color: var(--mac-text);
  border: 1px solid var(--mac-border);
  padding: 0 10px;
  height: var(--control-height);
  border-radius: var(--control-radius);
  cursor: pointer;
}
button:disabled { opacity: .5; cursor: not-allowed; }
.test-result { font-size: 12px; grid-column: 1 / -1; }
.test-result:empty { display: none; }
.test-result p { margin: 4px 0; }
</style>
