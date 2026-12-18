const THEME_KEY = 'theme'

export type ThemeMode = 'light' | 'dark' | 'systemdefault'

export function resolveActiveTheme(mode?: ThemeMode | string | null): 'light' | 'dark' {
  if (mode === 'dark') return 'dark'
  if (mode === 'light') return 'light'
  if (mode === 'systemdefault' && typeof window !== 'undefined') {
    return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
  }
  if (typeof document !== 'undefined' && document.documentElement.classList.contains('dark')) {
    return 'dark'
  }
  return 'light'
}

export function applyTheme(mode: ThemeMode) {
  const resolved = resolveActiveTheme(mode)
  document.documentElement.classList.remove('dark', 'light')
  document.documentElement.classList.add(resolved)
}

export function initTheme() {
  const saved = localStorage.getItem(THEME_KEY) as ThemeMode | null
  // 未选过主题时默认采用亮色模式（light），确保界面与设置选择器状态明确一致
  const initial: ThemeMode = saved === 'dark' || saved === 'light' ? saved : 'light'
  if (!saved) {
    localStorage.setItem(THEME_KEY, initial)
  }
  applyTheme(initial)
}

export function setTheme(mode: ThemeMode) {
  const normalized: 'light' | 'dark' = resolveActiveTheme(mode)
  localStorage.setItem(THEME_KEY, normalized)
  applyTheme(normalized)
}

export function getCurrentTheme(): 'light' | 'dark' {
  const saved = localStorage.getItem(THEME_KEY)
  if (saved === 'dark' || saved === 'light') return saved
  return resolveActiveTheme(saved)
}
