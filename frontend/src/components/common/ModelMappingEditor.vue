<template>
  <div class="model-mapping-editor">
    <div class="editor-header">
      <label class="editor-label">
        <span>{{ $t('components.provider.modelMapping.label') }}</span>
      </label>
      <button type="button" class="examples-toggle" :aria-expanded="showExamples" @click="showExamples = !showExamples">
        {{ locale.startsWith('zh') ? (showExamples ? '收起示例' : '查看示例') : (showExamples ? 'Hide examples' : 'Show examples') }}
      </button>
    </div>

    <!-- 已添加的映射规则列表 -->
    <div v-if="mappingList.length > 0" class="mapping-list">
      <div
        v-for="(mapping, index) in mappingList"
        :key="index"
        class="mapping-row"
      >
        <div class="mapping-content">
          <code class="mapping-key" :class="{ wildcard: isWildcard(mapping.key) }">
            {{ mapping.key }}
          </code>
          <svg class="mapping-arrow" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
            <path
              d="M6 4l4 4-4 4"
              fill="none"
              stroke="currentColor"
              stroke-width="1.5"
              stroke-linecap="round"
              stroke-linejoin="round"
            />
          </svg>
          <code class="mapping-value" :class="{ wildcard: isWildcard(mapping.value) }">
            {{ mapping.value }}
          </code>
        </div>
        <button
          type="button"
          class="mapping-remove"
          :aria-label="$t('components.provider.modelMapping.remove')"
          @click="removeMapping(index)"
        >
          <svg viewBox="0 0 12 12" width="10" height="10" aria-hidden="true">
            <path
              d="M3 3l6 6M9 3l-6 6"
              stroke="currentColor"
              stroke-width="1.5"
              stroke-linecap="round"
            />
          </svg>
        </button>
      </div>
    </div>

    <!-- 添加新映射规则输入框 -->
    <div class="mapping-input-row">
      <BaseInput
        v-model="newKey"
        type="text"
        :placeholder="$t('components.provider.modelMapping.keyPlaceholder')"
        @keydown.enter.prevent="focusValueInput"
      />
      <svg class="input-arrow" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
        <path
          d="M6 4l4 4-4 4"
          fill="none"
          stroke="currentColor"
          stroke-width="1.5"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
      </svg>
      <BaseInput
        ref="valueInputRef"
        v-model="newValue"
        type="text"
        :placeholder="$t('components.provider.modelMapping.valuePlaceholder')"
        @keydown.enter.prevent="addMapping"
      />
      <BaseButton
        type="button"
        variant="outline"
        @click="addMapping"
      >
        {{ $t('components.provider.modelMapping.add') }}
      </BaseButton>
    </div>

    <!-- 映射示例和说明 -->
    <div v-if="showExamples" class="help-text">
      <p class="help-example">
        <strong>{{ $t('components.provider.modelMapping.examples.title') }}</strong>
      </p>
      <ul class="help-list">
        <li>
          <code>claude-sonnet-4</code> → <code>anthropic/claude-sonnet-4</code><br />
          <span class="help-desc">{{ $t('components.provider.modelMapping.examples.exact') }}</span>
        </li>
        <li>
          <code>claude-*</code> → <code>anthropic/claude-*</code><br />
          <span class="help-desc">{{ $t('components.provider.modelMapping.examples.wildcard') }}</span>
        </li>
        <li>
          <code>gpt-*</code> → <code>openai/gpt-*</code><br />
          <span class="help-desc">{{ $t('components.provider.modelMapping.examples.prefix') }}</span>
        </li>
      </ul>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseInput from './BaseInput.vue'
import BaseButton from './BaseButton.vue'

const { locale } = useI18n()
const showExamples = ref(false)

interface Props {
  modelValue?: Record<string, string>
}

interface Emits {
  (e: 'update:modelValue', value: Record<string, string>): void
}

const props = defineProps<Props>()
const emit = defineEmits<Emits>()

// 将 Record<string, string> 转换为数组便于展示
const mappingList = computed(() => {
  if (!props.modelValue) return []
  return Object.entries(props.modelValue).map(([key, value]) => ({ key, value }))
})

const newKey = ref('')
const newValue = ref('')
const valueInputRef = ref<InstanceType<typeof BaseInput> | null>(null)

const isWildcard = (text: string) => text.includes('*')

const focusValueInput = () => {
  valueInputRef.value?.$el.focus()
}

const addMapping = () => {
  const key = newKey.value.trim()
  const value = newValue.value.trim()

  if (!key || !value) return

  // 添加到映射列表
  const updated = { ...props.modelValue }
  updated[key] = value
  emit('update:modelValue', updated)

  // 清空输入框
  newKey.value = ''
  newValue.value = ''
}

const removeMapping = (index: number) => {
  const mapping = mappingList.value[index]
  if (!mapping) return

  const updated = { ...props.modelValue }
  delete updated[mapping.key]
  emit('update:modelValue', updated)
}
</script>

<style scoped>
.model-mapping-editor {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.editor-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.examples-toggle {
  background: none;
  border: 0;
  color: var(--mac-accent);
  cursor: pointer;
  font-size: 12px;
  padding: 2px 0;
}

.editor-label {
  display: flex;
  align-items: center;
  gap: 6px;
  font-weight: 500;
  font-size: 0.875rem;
  color: var(--mac-text);
}

.mapping-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 5px;
  background-color: var(--mac-surface-strong);
  border-radius: 8px;
}

.mapping-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 10px;
  background-color: var(--mac-surface);
  border: 1px solid var(--mac-border);
  border-radius: 6px;
  transition: all 0.2s;
}

.mapping-row:hover {
  background-color: var(--mac-divider);
}

.mapping-content {
  display: flex;
  align-items: center;
  gap: 10px;
  flex: 1;
  min-width: 0;
}

.mapping-key,
.mapping-value {
  padding: 3px 7px;
  background-color: var(--mac-surface-strong);
  border: 1px solid var(--mac-border);
  border-radius: 4px;
  font-family: var(--font-mono);
  font-size: 0.75rem;
  color: var(--mac-text);
  word-break: break-all;
}

.mapping-key.wildcard,
.mapping-value.wildcard {
  color: var(--mac-accent);
  font-weight: 500;
}

.mapping-arrow {
  flex-shrink: 0;
  color: var(--mac-text-secondary);
}

.mapping-remove {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 4px;
  border: none;
  background: none;
  color: var(--mac-text-secondary);
  cursor: pointer;
  border-radius: 3px;
  flex-shrink: 0;
  transition: all 0.2s;
}

.mapping-remove:hover {
  color: var(--error);
  background-color: var(--error-bg);
}

.mapping-input-row {
  display: flex;
  gap: 8px;
  align-items: center;
}

.mapping-input-row :deep(input) {
  flex: 1;
  min-width: 0;
  font-family: var(--font-mono);
}

.input-arrow {
  flex-shrink: 0;
  color: var(--mac-text-secondary);
}

.help-text {
  padding: 12px;
  background-color: var(--mac-surface-strong);
  border-radius: 8px;
  font-size: 0.8125rem;
  color: var(--mac-text-secondary);
}

.help-example {
  margin-bottom: 8px;
  color: var(--mac-text);
}

.help-list {
  margin: 0;
  padding-left: 20px;
  list-style: disc;
}

.help-list li {
  margin-bottom: 8px;
  line-height: 1.5;
}

.help-list code {
  padding: 2px 6px;
  background-color: var(--mac-surface);
  border: 1px solid var(--mac-border);
  border-radius: 4px;
  font-family: var(--font-mono);
  font-size: 0.75rem;
  color: var(--mac-accent);
}

.help-desc {
  font-size: 0.75rem;
  color: var(--mac-text-secondary);
  font-style: italic;
}
</style>
