<script setup lang="ts">
import { ref, computed, watch, nextTick } from 'vue'
import ProviderInfoSettings from './ProviderInfoSettings.vue'
import type { UpstreamInfoConfig } from '../../services/providerInfo'
import { useI18n } from 'vue-i18n'
import {
  Listbox,
  ListboxButton,
  ListboxOptions,
  ListboxOption,
} from '@headlessui/vue'
import BaseModal from '../common/BaseModal.vue'
import BaseButton from '../common/BaseButton.vue'
import BaseInput from '../common/BaseInput.vue'
import ModelWhitelistEditor from '../common/ModelWhitelistEditor.vue'
import ModelMappingEditor from '../common/ModelMappingEditor.vue'
import InfoTip from '../common/InfoTip.vue'
import lobeIcons from '../../icons/lobeIconMap'

export type ProviderTab = 'claude' | 'codex' | 'gemini' | 'gpt-image' | 'others'

export interface ProviderFormState {
  upstreamInfo?: UpstreamInfoConfig
  name: string
  apiUrl: string
  officialSite: string
  apiKey: string
  apiEndpoint?: string
  upstreamProtocol?: string
  openAIEndpointMode?: string
  codexMultiAgentNamespaceRewrite?: boolean
  bridgeResponsesInstructions?: boolean
  forceResponsesStoreFalse?: boolean
  fixFunctionCallFragments?: boolean
  dropResponsesFieldsText?: string
  dropImageFieldsText?: string
  imageAsyncMode?: boolean
  icon: string
  level?: number
  supportedModels?: Record<string, boolean>
  modelMapping?: Record<string, string>
  cliConfig?: Record<string, any>
  enabled: boolean
  availabilityMonitorEnabled?: boolean
  connectivityAutoBlacklist?: boolean
  neverBlacklist?: boolean
  maxConcurrencyText?: string
  concurrencyOverflow?: string
  concurrencyWaitSecondsText?: string
  concurrencyGroup?: string
  [key: string]: any
}

export interface OptionItem {
  value: string
  label: string
  desc?: string
}

const props = defineProps<{
  open: boolean
  editingId: number | null
  tabId: ProviderTab
  form: ProviderFormState
  errors: Record<string, string>
  resolvedTheme: 'light' | 'dark'
  upstreamProtocolOptions: OptionItem[]
  openAiEndpointModeOptions: OptionItem[]
  authTypeOptions: OptionItem[]
  selectedAuthType: string
  customAuthHeader: string
  iconSearchQuery: string
  filteredIconOptions: string[]
  getLevelDescription: (level: number) => string
  activeProxyState: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'submit'): void
  (e: 'submit-and-apply'): void
  (e: 'update:selectedAuthType', value: string): void
  (e: 'update:customAuthHeader', value: string): void
  (e: 'update:iconSearchQuery', value: string): void
}>()

const { t, locale } = useI18n()

type FormTab = 'general' | 'protocol' | 'routing'
const activeFormTab = ref<FormTab>('general')

const iconSvg = (name: string) => {
  if (!name) return ''
  return lobeIcons[name.toLowerCase()] ?? ''
}

const modalTitle = computed(() =>
  props.editingId ? t('components.main.form.editTitle') : t('components.main.form.createTitle')
)

const activeMaxConcurrency = computed(() => {
  const n = Number((props.form.maxConcurrencyText ?? '').trim())
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : 0
})

const concurrencyOverflowOptions = computed<OptionItem[]>(() => [
  {
    value: 'wait',
    label: t('components.main.form.concurrencyOverflow.wait'),
    desc: t('components.main.form.concurrencyOverflow.waitDesc'),
  },
  {
    value: 'wait_failover',
    label: t('components.main.form.concurrencyOverflow.waitFailover'),
    desc: t('components.main.form.concurrencyOverflow.waitFailoverDesc'),
  },
  {
    value: 'failover',
    label: t('components.main.form.concurrencyOverflow.failover'),
    desc: t('components.main.form.concurrencyOverflow.failoverDesc'),
  },
])

const waitTimeoutPlaceholder = computed(() =>
  props.form.concurrencyOverflow === 'wait_failover'
    ? t('components.main.form.placeholders.concurrencyWaitFailoverSeconds')
    : t('components.main.form.placeholders.concurrencyWaitSeconds')
)

const zh = computed(() => locale.value.startsWith('zh'))
const tabs = computed(() => [
  { id: 'general', label: zh.value ? '基础配置' : 'General' },
  { id: 'routing', label: zh.value ? '调度与模型' : 'Routing & models' },
  { id: 'protocol', label: zh.value ? '协议兼容' : 'Compatibility' },
] as const)
const showKey = ref(false)
const customAuth = ref(false)
const balanceOpen = ref(false)

watch(() => props.open, (isOpen) => {
  if (!isOpen) return
  activeFormTab.value = 'general'
  showKey.value = false
  customAuth.value = !!props.customAuthHeader.trim()
  const info: (UpstreamInfoConfig & { enabled?: boolean }) | undefined = props.form.upstreamInfo
  balanceOpen.value = info?.enabled ?? !!info?.type
  revealError()
}, { immediate: true })

function revealError() {
  if (props.errors.name || props.errors.apiUrl) activeFormTab.value = 'general'
  else if (props.errors.maxConcurrency) activeFormTab.value = 'routing'
}
watch(() => [props.errors.name, props.errors.apiUrl, props.errors.maxConcurrency], revealError)

function revealInvalid(event: Event) {
  const input = event.target as HTMLInputElement
  if (input.closest('details')) balanceOpen.value = true
  activeFormTab.value = input.closest('.routing') ? 'routing' : 'general'
  nextTick(() => input.form?.querySelector<HTMLElement>(':invalid')?.focus())
}

function submit() {
  emit('submit')
  // Repeated submissions may produce the same validation error.
  nextTick(revealError)
}

function changeAuth(event: Event) {
  const value = (event.target as HTMLSelectElement).value
  customAuth.value = value === 'custom'
  if (!customAuth.value) {
    emit('update:customAuthHeader', '')
    emit('update:selectedAuthType', value)
  }
}

const label = (key: string) => t('components.main.form.labels.' + key)
const hint = (key: string) => t('components.main.form.hints.' + key)
const placeholder = (key: string) => t('components.main.form.placeholders.' + key)
const routingSwitches = computed(() => [
  { field: 'availabilityMonitorEnabled', key: 'availabilityMonitor', visible: true },
  { field: 'connectivityAutoBlacklist', key: 'connectivityAutoBlacklist', visible: props.form.availabilityMonitorEnabled },
  { field: 'neverBlacklist', key: 'neverBlacklist', visible: props.tabId !== 'others' },
].filter(item => item.visible))
const protocolSwitches = computed(() => {
  switch (props.tabId) {
    case 'codex': return ['codexMultiAgentNamespaceRewrite', 'bridgeResponsesInstructions', 'forceResponsesStoreFalse']
    case 'gemini': return ['fixFunctionCallFragments']
    case 'gpt-image': return ['imageAsyncMode']
    default: return []
  }
})
</script>

<template>
  <BaseModal :open="open" :title="modalTitle" @close="emit('close')">
    <div class="modal-tabs">
      <button v-for="tab in tabs" :key="tab.id" type="button"
        :aria-pressed="activeFormTab === tab.id" @click="activeFormTab = tab.id">
        {{ tab.label }}
      </button>
    </div>
    <form id="provider-edit-form" @submit.prevent="submit" @invalid.capture="revealInvalid">
      <div v-show="activeFormTab === 'general'" class="pane">
        <div class="grid name-row">
          <div class="form-field">
            <span><label for="provider-name">{{ label('name') }}</label>
              <InfoTip v-if="editingId && tabId !== 'gemini'" :text="t('components.main.form.renameHint')" />
              <span v-if="errors.name" class="field-error">{{ errors.name }}</span>
            </span>
            <BaseInput id="provider-name" v-model="form.name" :placeholder="placeholder('name')" :disabled="!!editingId && tabId === 'gemini'" required />
          </div>
          <div class="switch-row enabled">
            {{ label('enabled') }}
            <label class="mac-switch sm">
              <input v-model="form.enabled" type="checkbox" :aria-label="label('enabled')" />
              <span></span>
            </label>
          </div>
        </div>
        <div class="grid">
          <label class="form-field">
            <span>{{ label('apiUrl') }} <span v-if="errors.apiUrl" class="field-error">{{ errors.apiUrl }}</span></span>
            <BaseInput v-model="form.apiUrl" :placeholder="placeholder('apiUrl')" required :class="{ 'has-error': !!errors.apiUrl }" />
          </label>
          <div class="form-field">
            <span>{{ label('apiKey') }}</span>
            <div class="secret">
              <BaseInput v-model="form.apiKey" :type="showKey ? 'text' : 'password'" :aria-label="label('apiKey')" :placeholder="placeholder('apiKey')" />
              <button type="button" :aria-pressed="showKey" @click="showKey = !showKey">
                {{ zh ? (showKey ? '隐藏' : '显示') : (showKey ? 'Hide' : 'Show') }}
              </button>
            </div>
          </div>
          <div v-if="tabId !== 'gemini' && tabId !== 'gpt-image'" class="form-field">
            <span><label for="provider-upstreamProtocol">{{ label('upstreamProtocol') }}</label> <InfoTip :text="hint('upstreamProtocol')" /></span>
            <select id="provider-upstreamProtocol" v-model="form.upstreamProtocol">
              <option v-for="opt in upstreamProtocolOptions" :key="opt.value" :value="opt.value" :title="opt.desc">{{ opt.label }}</option>
            </select>
          </div>
          <div class="form-field">
            <span><label for="provider-level">{{ zh ? '调度等级 Level' : 'Routing level' }}</label> <InfoTip :text="hint('level')" /></span>
            <select id="provider-level" :value="form.level || 1" @change="form.level = Number(($event.target as HTMLSelectElement).value)">
              <option v-for="level in 10" :key="level" :value="level">Level {{ level }} · {{ getLevelDescription(level) }}</option>
            </select>
          </div>
        </div>
        <div v-if="tabId !== 'gemini'" class="grid">
          <div class="form-field">
            <span><label for="provider-apiEndpoint">{{ label('apiEndpoint') }}</label> <InfoTip :text="hint('apiEndpoint')" /></span>
            <BaseInput id="provider-apiEndpoint" v-model="form.apiEndpoint" :placeholder="placeholder('apiEndpoint')" />
          </div>
          <div class="form-field">
            <span>{{ label('connectivityAuthType') }} <InfoTip :text="hint('connectivityAuthType')" /></span>
            <div class="auth">
              <select :aria-label="label('connectivityAuthType')" :value="customAuth ? 'custom' : selectedAuthType" @change="changeAuth">
                <option v-for="opt in authTypeOptions" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
                <option value="custom">{{ zh ? '自定义' : 'Custom' }}</option>
              </select>
              <BaseInput v-if="customAuth" :model-value="customAuthHeader" :placeholder="placeholder('customAuthHeader')"
                required @update:model-value="emit('update:customAuthHeader', $event)" />
            </div>
          </div>
        </div>
        <details>
          <summary>{{ zh ? '外观图标与官网地址' : 'Icon and website' }}</summary>
          <div class="grid">
            <div class="form-field">
              <span>{{ t('components.main.form.labels.icon') }}</span>
              <Listbox v-model="form.icon" v-slot="{ open: iconOpen }" class="w-full">
                <div class="icon-select">
                  <ListboxButton class="icon-select-button">
                    <span class="icon-preview" v-html="iconSvg(form.icon)" aria-hidden="true"></span>
                    <span class="icon-select-label">{{ form.icon }}</span>
                    <svg viewBox="0 0 20 20" aria-hidden="true">
                      <path d="M6 8l4 4 4-4" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" fill="none" />
                    </svg>
                  </ListboxButton>
                  <ListboxOptions v-if="iconOpen" class="icon-select-options">
                    <div class="icon-search-wrapper">
                      <input
                        :value="iconSearchQuery"
                        type="text"
                        class="icon-search-input"
                        :placeholder="t('components.main.form.placeholders.searchIcon')"
                        @input="emit('update:iconSearchQuery', ($event.target as HTMLInputElement).value)"
                        @click.stop
                        @keydown.stop
                      />
                    </div>
                    <ListboxOption
                      v-for="iconName in filteredIconOptions"
                      :key="iconName"
                      :value="iconName"
                      v-slot="{ active, selected }"
                    >
                      <div :class="['icon-option', { active, selected }]">
                        <span class="icon-preview" v-html="iconSvg(iconName)" aria-hidden="true"></span>
                        <span class="icon-name">{{ iconName }}</span>
                      </div>
                    </ListboxOption>
                    <div v-if="filteredIconOptions.length === 0" class="icon-no-results">
                      {{ t('components.main.form.noIconResults') }}
                    </div>
                  </ListboxOptions>
                </div>
              </Listbox>
            </div>
            <label class="form-field">
              <span>{{ label('officialSite') }}</span>
              <BaseInput v-model="form.officialSite" :placeholder="placeholder('officialSite')" />
            </label>
          </div>
        </details>
        <details :open="balanceOpen" @toggle="balanceOpen = ($event.target as HTMLDetailsElement).open">
          <summary>{{ zh ? '上游账户与余额查询' : 'Upstream account and balance' }}</summary>
          <ProviderInfoSettings :form="form" :open="open" />
        </details>
      </div>

      <div v-show="activeFormTab === 'routing'" class="pane routing">
        <div class="grid concurrency">
          <div class="form-field">
            <span><label for="provider-maxConcurrencyText">{{ zh ? '最大并发' : 'Max concurrency' }}</label> <InfoTip :text="hint('maxConcurrency')" /></span>
            <BaseInput id="provider-maxConcurrencyText" v-model="form.maxConcurrencyText" type="number" :placeholder="placeholder('maxConcurrency')" />
            <span v-if="errors.maxConcurrency" class="field-error">{{ errors.maxConcurrency }}</span>
          </div>
          <template v-if="activeMaxConcurrency > 0">
            <div class="form-field">
              <span><label for="provider-concurrencyOverflow">{{ zh ? '溢出策略' : 'Overflow' }}</label> <InfoTip :text="hint('concurrencyOverflow')" /></span>
              <select id="provider-concurrencyOverflow" :value="form.concurrencyOverflow || 'wait'" @change="form.concurrencyOverflow = ($event.target as HTMLSelectElement).value">
                <option v-for="opt in concurrencyOverflowOptions" :key="opt.value" :value="opt.value" :title="opt.desc">{{ opt.label }}</option>
              </select>
            </div>
            <div v-if="form.concurrencyOverflow !== 'failover'" class="form-field">
              <span><label for="provider-concurrencyWaitSecondsText">{{ zh ? '排队等待秒数' : 'Queue timeout (s)' }}</label> <InfoTip :text="hint('concurrencyWaitSeconds')" /></span>
              <BaseInput id="provider-concurrencyWaitSecondsText" v-model="form.concurrencyWaitSecondsText" type="number" :placeholder="waitTimeoutPlaceholder" />
            </div>
            <div class="form-field">
              <span><label for="provider-concurrencyGroup">{{ zh ? '共享并发组' : 'Shared group' }}</label> <InfoTip :text="hint('concurrencyGroup')" /></span>
              <BaseInput id="provider-concurrencyGroup" v-model="form.concurrencyGroup" :placeholder="placeholder('concurrencyGroup')" />
            </div>
          </template>
        </div>
        <ModelWhitelistEditor v-model="form.supportedModels" />
        <ModelMappingEditor v-model="form.modelMapping" />
        <div class="switch-list">
          <div v-for="item in routingSwitches" :key="item.field" class="switch-row">
            {{ zh && item.key === 'connectivityAutoBlacklist' ? '连通性自动拉黑' : label(item.key) }} <InfoTip :text="hint(item.key)" />
            <label class="mac-switch sm">
              <input v-model="form[item.field]" type="checkbox" :aria-label="label(item.key)" />
              <span></span>
            </label>
          </div>
        </div>
      </div>

      <div v-show="activeFormTab === 'protocol'" class="pane">
        <div v-if="tabId === 'codex'" class="grid">
          <div class="form-field">
            <span><label for="provider-openAIEndpointMode">{{ label('openAIEndpointMode') }}</label> <InfoTip :text="hint('openAIEndpointMode')" /></span>
            <select id="provider-openAIEndpointMode" v-model="form.openAIEndpointMode">
              <option v-for="opt in openAiEndpointModeOptions" :key="opt.value" :value="opt.value" :title="opt.desc">{{ opt.label }}</option>
            </select>
          </div>
          <div class="form-field">
            <span><label for="provider-dropResponsesFieldsText">{{ label('dropResponsesFields') }}</label> <InfoTip :text="hint('dropResponsesFields')" /></span>
            <BaseInput id="provider-dropResponsesFieldsText" v-model="form.dropResponsesFieldsText" :placeholder="placeholder('dropResponsesFields')" />
          </div>
        </div>
        <div v-if="tabId === 'gpt-image'" class="form-field">
          <span><label for="provider-dropImageFieldsText">{{ label('dropImageFields') }}</label> <InfoTip :text="hint('dropImageFields')" /></span>
          <BaseInput id="provider-dropImageFieldsText" v-model="form.dropImageFieldsText" :placeholder="placeholder('dropImageFields')" />
        </div>
        <div v-if="protocolSwitches.length" class="switch-list">
          <div v-for="key in protocolSwitches" :key="key" class="switch-row">
            {{ label(key) }} <InfoTip :text="key === 'fixFunctionCallFragments' ? label('fixFunctionCallFragmentsHint') : hint(key)" />
            <label class="mac-switch sm">
              <input v-model="form[key]" type="checkbox" :aria-label="label(key)" />
              <span></span>
            </label>
          </div>
        </div>
        <p v-else>{{ zh ? '此平台无需额外的协议兼容配置。' : 'No additional compatibility settings for this platform.' }}</p>
      </div>
    </form>
    <template #footer>
      <BaseButton variant="outline" @click="emit('close')">{{ t('components.main.form.actions.cancel') }}</BaseButton>
      <BaseButton type="submit" form="provider-edit-form">{{ t('components.main.form.actions.save') }}</BaseButton>
    </template>
  </BaseModal>
</template>

<style scoped>
.modal-tabs { display: flex; gap: 4px; margin-bottom: 12px; }
.modal-tabs button, .secret button {
  font-size: 12px;
  color: var(--mac-text-secondary);
  background: transparent;
  border: 0;
  border-radius: var(--control-radius);
  padding: 6px 10px;
  cursor: pointer;
}
.modal-tabs button:hover { background: var(--mac-divider); }
.modal-tabs button[aria-pressed="true"] { background: var(--mac-accent); color: white; }
.pane, .grid { display: grid; gap: 10px 12px; grid-template-columns: minmax(0, 1fr); font-size: 13px; }
.grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.name-row { grid-template-columns: minmax(0, 2fr) minmax(0, 1fr); align-items: end; }
.concurrency { grid-template-columns: repeat(auto-fit, minmax(min(140px, 100%), 1fr)); }
.form-field > span, .auth, .switch-row { display: flex; gap: 5px; align-items: center; }
.form-field > span { min-height: 18px; }
select, .auth input { min-width: 0; width: 100%; text-overflow: ellipsis; }
.auth select:not(:only-child) { width: 40%; flex-shrink: 0; }
.secret { position: relative; }
.secret input { padding-right: 58px; }
.secret button { position: absolute; right: 1px; top: 1px; height: 30px; color: var(--mac-accent); }
.switch-list, .enabled { border: 1px solid var(--mac-border); border-radius: var(--control-radius); }
.switch-row { min-height: 40px; padding: 0 10px; }
.switch-row + .switch-row, details { border-top: 1px solid var(--mac-divider); }
.switch-row .mac-switch { margin-left: auto; flex-shrink: 0; }
.enabled { box-sizing: border-box; min-height: var(--control-height); }
summary { cursor: pointer; padding: 9px 0 0; font-weight: 500; }
details[open] summary { margin-bottom: 8px; }
.icon-select-options { bottom: 100%; margin: 0 0 4px; }
@media (max-width: 560px) {
  .grid { grid-template-columns: minmax(0, 1fr); }
  .concurrency { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .modal-tabs button { flex: 1; padding-inline: 3px; }
}
</style>
