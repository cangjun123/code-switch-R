<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import BaseModal from '../common/BaseModal.vue'
import BaseButton from '../common/BaseButton.vue'
import { copyText } from '../../utils/clipboard'
import { showToast } from '../../utils/toast'

defineProps<{
  open: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

const { locale } = useI18n()
const router = useRouter()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))

const defaultBaseOrigin = () => {
  if (typeof window === 'undefined') return 'http://127.0.0.1:18101'
  const proto = window.location.protocol || 'http:'
  const host = window.location.hostname || '127.0.0.1'
  return `${proto}//${host}:18101`
}

const customOrigin = ref(defaultBaseOrigin())
const cleanOrigin = computed(() => customOrigin.value.trim().replace(/\/+$/, '') || defaultBaseOrigin())

const endpoints = computed(() => [
  {
    id: 'codex',
    title: 'OpenAI / Codex CLI',
    url: `${cleanOrigin.value}/v1`,
    desc: isZh.value ? '支持 /v1/responses 与 /v1/chat/completions' : 'Supports /v1/responses & /v1/chat/completions',
  },
  {
    id: 'claude',
    title: 'Claude Code / Anthropic',
    url: cleanOrigin.value,
    desc: isZh.value ? 'ANTHROPIC_BASE_URL，支持 /v1/messages' : 'ANTHROPIC_BASE_URL (/v1/messages)',
  },
  {
    id: 'gemini',
    title: 'Gemini CLI / SDK',
    url: cleanOrigin.value,
    desc: isZh.value ? 'GEMINI_API_BASE / Google GenAI 原生路由' : 'Native /v1beta Gemini endpoint',
  },
  {
    id: 'image',
    title: 'GPT Image 生图',
    url: `${cleanOrigin.value}/v1/images/generations`,
    desc: isZh.value ? 'OpenAI 兼容图像生成端点' : 'OpenAI Images API endpoint',
  },
])

const copyItem = async (text: string) => {
  try {
    await copyText(text)
    showToast(isZh.value ? '已复制到剪贴板' : 'Copied to clipboard', 'success')
  } catch {
    showToast(isZh.value ? '复制失败' : 'Copy failed', 'error')
  }
}

const goToKeys = () => {
  emit('close')
  router.push('/keys')
}
</script>

<template>
  <BaseModal :open="open" :title="isZh ? '多设备云端网关接入信息' : 'Gateway Endpoint Guide'" @close="emit('close')">
    <div class="gateway-guide">
      <div class="origin-row">
        <label class="form-field">
          <span>{{ isZh ? '网关外部访问根地址（默认端口 :18101，如走反代可自行修改后再复制）' : 'External Gateway Base URL (:18101)' }}</span>
          <input v-model="customOrigin" type="text" class="base-input mono" />
        </label>
      </div>

      <div class="endpoint-list">
        <div v-for="ep in endpoints" :key="ep.id" class="endpoint-item">
          <div class="endpoint-meta">
            <div class="endpoint-title">{{ ep.title }}</div>
            <code class="endpoint-url">{{ ep.url }}</code>
            <div class="endpoint-desc">{{ ep.desc }}</div>
          </div>
          <button type="button" class="mini-copy-btn" @click="copyItem(ep.url)">
            {{ isZh ? '复制' : 'Copy' }}
          </button>
        </div>
      </div>
    </div>
    <template #footer>
      <BaseButton variant="outline" type="button" @click="goToKeys">
        🔑 {{ isZh ? '管理 API 密钥' : 'Manage API Keys' }}
      </BaseButton>
      <BaseButton type="button" @click="emit('close')">
        {{ isZh ? '完成' : 'Done' }}
      </BaseButton>
    </template>
  </BaseModal>
</template>

<style scoped>
.gateway-guide {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.endpoint-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.endpoint-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  border-radius: 8px;
  border: 1px solid var(--mac-border);
  background: var(--mac-surface-strong);
}

.endpoint-meta {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.endpoint-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--mac-text);
}

.endpoint-url {
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--mac-accent);
  word-break: break-all;
}

.endpoint-desc {
  font-size: 11.5px;
  color: var(--mac-text-secondary);
}

.mini-copy-btn {
  height: 28px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid var(--mac-border);
  background: var(--mac-surface);
  color: var(--mac-text);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  flex-shrink: 0;
}

.mini-copy-btn:hover {
  border-color: var(--mac-accent);
}
</style>
