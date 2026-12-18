import { LoadProviders, SaveProviders } from '../../bindings/codeswitch/services/providerservice'
import {
  GetProviders as GetGeminiProviders,
  AddProvider as AddGeminiProvider,
  UpdateProvider as UpdateGeminiProvider,
  DeleteProvider as DeleteGeminiProvider,
  ReorderProviders as ReorderGeminiProviders,
} from '../../bindings/codeswitch/services/geminiservice'
import type { Provider, GeminiProvider } from '../../bindings/codeswitch/services/models'
import { fetchAppSettings, saveAppSettings, type AppSettings } from './appSettings'
import {
  getBlacklistEnabled,
  setBlacklistEnabled,
  getLevelBlacklistEnabled,
  setLevelBlacklistEnabled,
  getBlacklistSettings,
  updateBlacklistSettings,
} from './settings'
import {
  listCodexRelayModelPrices,
  upsertCodexRelayModelPrice,
  type CodexRelayModelPrice,
} from './adminAuth'
import { Call } from '@wailsio/runtime'

export type BackupImportMode = 'merge' | 'overwrite'

export interface CodeSwitchBackupBundle {
  schema: 'codeswitch-r-backup'
  version: 1
  exportedAt: string
  providers?: {
    claude?: Provider[]
    codex?: Provider[]
    'gpt-image'?: Provider[]
    gemini?: GeminiProvider[]
  }
  appSettings?: AppSettings | null
  blacklist?: {
    enabled: boolean
    levelEnabled: boolean
    failureThreshold: number
    durationMinutes: number
  }
  customModelPrices?: CodexRelayModelPrice[]
}

export interface BackupPreviewSummary {
  exportedAt: string
  claudeCount: number
  codexCount: number
  gptImageCount: number
  geminiCount: number
  customPriceCount: number
  hasAppSettings: boolean
  hasBlacklist: boolean
}

export async function exportCodeSwitchBackup(): Promise<void> {
  const [
    claude,
    codex,
    gptImage,
    gemini,
    appSettings,
    blEnabled,
    blLevelEnabled,
    blSettings,
    allPrices,
  ] = await Promise.all([
    LoadProviders('claude').catch(() => [] as Provider[]),
    LoadProviders('codex').catch(() => [] as Provider[]),
    LoadProviders('gpt-image').catch(() => [] as Provider[]),
    GetGeminiProviders().catch(() => [] as GeminiProvider[]),
    fetchAppSettings().catch(() => null),
    getBlacklistEnabled().catch(() => false),
    getLevelBlacklistEnabled().catch(() => false),
    getBlacklistSettings().catch(() => ({ failureThreshold: 3, durationMinutes: 30 })),
    listCodexRelayModelPrices().catch(() => [] as CodexRelayModelPrice[]),
  ])

  const customModelPrices = (allPrices || []).filter((p) => p.source === 'custom')

  const bundle: CodeSwitchBackupBundle = {
    schema: 'codeswitch-r-backup',
    version: 1,
    exportedAt: new Date().toISOString(),
    providers: {
      claude: claude || [],
      codex: codex || [],
      'gpt-image': gptImage || [],
      gemini: gemini || [],
    },
    appSettings,
    blacklist: {
      enabled: blEnabled,
      levelEnabled: blLevelEnabled,
      failureThreshold: blSettings.failureThreshold,
      durationMinutes: blSettings.durationMinutes,
    },
    customModelPrices,
  }

  const json = JSON.stringify(bundle, null, 2)
  const blob = new Blob([json], { type: 'application/json;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const dateTag = new Date().toISOString().slice(0, 10)
  const link = document.createElement('a')
  link.href = url
  link.download = `codeswitch-config-${dateTag}.json`
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function parseCodeSwitchBackup(rawText: string): {
  bundle: CodeSwitchBackupBundle
  summary: BackupPreviewSummary
} {
  let parsed: any
  try {
    parsed = JSON.parse(rawText)
  } catch {
    throw new Error('无效的 JSON 文件格式')
  }

  if (!parsed || typeof parsed !== 'object') {
    throw new Error('备份文件内容为空或结构无效')
  }

  if (
    parsed.schema !== 'codeswitch-r-backup' &&
    !parsed.providers &&
    !parsed.appSettings
  ) {
    throw new Error('不是有效的 CodeSwitch 配置备份文件')
  }

  const bundle: CodeSwitchBackupBundle = {
    schema: 'codeswitch-r-backup',
    version: 1,
    exportedAt: typeof parsed.exportedAt === 'string' ? parsed.exportedAt : '',
    providers: parsed.providers && typeof parsed.providers === 'object' ? parsed.providers : {},
    appSettings: parsed.appSettings && typeof parsed.appSettings === 'object' ? parsed.appSettings : null,
    blacklist: parsed.blacklist && typeof parsed.blacklist === 'object' ? parsed.blacklist : undefined,
    customModelPrices: Array.isArray(parsed.customModelPrices) ? parsed.customModelPrices : [],
  }

  const summary: BackupPreviewSummary = {
    exportedAt: bundle.exportedAt,
    claudeCount: Array.isArray(bundle.providers?.claude) ? bundle.providers!.claude!.length : 0,
    codexCount: Array.isArray(bundle.providers?.codex) ? bundle.providers!.codex!.length : 0,
    gptImageCount: Array.isArray(bundle.providers?.['gpt-image']) ? bundle.providers!['gpt-image']!.length : 0,
    geminiCount: Array.isArray(bundle.providers?.gemini) ? bundle.providers!.gemini!.length : 0,
    customPriceCount: bundle.customModelPrices?.length ?? 0,
    hasAppSettings: !!bundle.appSettings,
    hasBlacklist: !!bundle.blacklist,
  }

  return { bundle, summary }
}

function mergeStandardProviders(existing: Provider[], incoming: Provider[]): Provider[] {
  const result = existing.map((item) => ({ ...item }))
  let maxId = result.reduce((acc, item) => Math.max(acc, Number(item.id) || 0), 0)

  for (const inc of incoming) {
    if (!inc || !inc.name) continue
    const key = inc.name.trim().toLowerCase()
    const idx = result.findIndex((item) => (item.name || '').trim().toLowerCase() === key)
    if (idx >= 0) {
      result[idx] = { ...inc, id: result[idx].id } as Provider
    } else {
      maxId += 1
      result.push({ ...inc, id: Number(inc.id) > 0 && !result.some((r) => r.id === inc.id) ? inc.id : maxId } as Provider)
    }
  }
  return result
}

export async function importCodeSwitchBackup(
  bundle: CodeSwitchBackupBundle,
  mode: BackupImportMode = 'merge',
): Promise<void> {
  const stdKinds: Array<'claude' | 'codex' | 'gpt-image'> = ['claude', 'codex', 'gpt-image']

  for (const kind of stdKinds) {
    const incoming = bundle.providers?.[kind]
    if (!Array.isArray(incoming)) continue
    if (mode === 'overwrite') {
      await SaveProviders(kind, incoming)
    } else if (incoming.length > 0) {
      const current = (await LoadProviders(kind).catch(() => [])) || []
      const merged = mergeStandardProviders(current, incoming)
      await SaveProviders(kind, merged)
    }
  }

  if (Array.isArray(bundle.providers?.gemini)) {
    const incomingGemini = bundle.providers!.gemini!
    const currentGemini = (await GetGeminiProviders().catch(() => [])) || []

    if (mode === 'overwrite') {
      const incomingIds = new Set(incomingGemini.map((p) => p.id).filter(Boolean))
      for (const cur of currentGemini) {
        if (!incomingIds.has(cur.id)) {
          await DeleteProviderSafe(cur.id)
        }
      }
      const remaining = (await GetGeminiProviders().catch(() => [])) || []
      const remainingIds = new Set(remaining.map((p) => p.id))
      for (const inc of incomingGemini) {
        if (inc.id && remainingIds.has(inc.id)) {
          await UpdateGeminiProvider(inc)
        } else {
          await AddGeminiProvider(inc)
        }
      }
      const orderedIds = incomingGemini.map((p) => p.id).filter(Boolean)
      if (orderedIds.length > 0) {
        await ReorderGeminiProviders(orderedIds).catch(() => {})
      }
    } else if (incomingGemini.length > 0) {
      for (const inc of incomingGemini) {
        const match = currentGemini.find(
          (c) =>
            (inc.id && c.id === inc.id) ||
            (c.name || '').trim().toLowerCase() === (inc.name || '').trim().toLowerCase(),
        )
        if (match) {
          await UpdateGeminiProvider({ ...inc, id: match.id } as GeminiProvider)
        } else {
          await AddGeminiProvider(inc)
        }
      }
    }
  }

  if (bundle.appSettings) {
    await saveAppSettings(bundle.appSettings)
    if (typeof bundle.appSettings.auto_connectivity_test === 'boolean') {
      await Call.ByName(
        'codeswitch/services.HealthCheckService.SetAutoAvailabilityPolling',
        bundle.appSettings.auto_connectivity_test,
      ).catch(() => {})
    }
  }

  if (bundle.blacklist) {
    await setBlacklistEnabled(!!bundle.blacklist.enabled)
    await setLevelBlacklistEnabled(!!bundle.blacklist.levelEnabled)
    if (bundle.blacklist.failureThreshold > 0 && bundle.blacklist.durationMinutes > 0) {
      await updateBlacklistSettings(bundle.blacklist.failureThreshold, bundle.blacklist.durationMinutes)
    }
  }

  if (Array.isArray(bundle.customModelPrices) && bundle.customModelPrices.length > 0) {
    for (const price of bundle.customModelPrices) {
      if (!price?.model) continue
      await upsertCodexRelayModelPrice({
        model: price.model,
        input: price.input || '0',
        cachedInput: price.cachedInput || '0',
        output: price.output || '0',
        reasoningOutput: price.reasoningOutput || '0',
      }).catch(() => {})
    }
  }

  window.dispatchEvent(new CustomEvent('providers-updated'))
  window.dispatchEvent(new CustomEvent('app-settings-updated'))
}

async function DeleteProviderSafe(id: string) {
  try {
    await DeleteGeminiProvider(id)
  } catch {
    // ignore already removed
  }
}
