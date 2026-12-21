import { useSyncExternalStore } from 'react'

// The <meta name="color-scheme"> is the source of truth: "light dark" follows the system, "light"/"dark" pin it.
const STORAGE_KEY = 'color-scheme'

type ColorScheme = 'light' | 'dark'

const systemQuery = () => window.matchMedia('(prefers-color-scheme: dark)')

function metaElement() {
  return document.querySelector<HTMLMetaElement>('meta[name="color-scheme"]')
}

function pinnedScheme(): ColorScheme | null {
  const content = metaElement()?.content
  return content === 'light' || content === 'dark' ? content : null
}

function storedScheme(): ColorScheme | null {
  try {
    const value = localStorage.getItem(STORAGE_KEY)
    return value === 'light' || value === 'dark' ? value : null
  } catch {
    return null
  }
}

function applyScheme(scheme: ColorScheme | null) {
  const meta = metaElement()
  if (meta) meta.content = scheme ?? 'light dark'
}

export function toggleColorScheme() {
  const system: ColorScheme = systemQuery().matches ? 'dark' : 'light'
  const rendered = pinnedScheme() ?? system
  const target: ColorScheme = rendered === 'dark' ? 'light' : 'dark'
  // Matching the system means undoing the override, so stop pinning instead of storing it
  const next = target === system ? null : target

  try {
    if (next) localStorage.setItem(STORAGE_KEY, next)
    else localStorage.removeItem(STORAGE_KEY)
  } catch {
    // Storage can be blocked; the scheme still applies for this page view
  }
  applyScheme(next)
}

/** Follows overrides made in other tabs. Returns a cleanup function. */
export function syncColorSchemeAcrossTabs() {
  const onStorage = (event: StorageEvent) => {
    if (event.key === STORAGE_KEY || event.key === null) applyScheme(storedScheme())
  }
  window.addEventListener('storage', onStorage)
  return () => window.removeEventListener('storage', onStorage)
}

function subscribeScheme(onChange: () => void) {
  const query = systemQuery()
  const observer = new MutationObserver(onChange)
  const meta = metaElement()
  if (meta) observer.observe(meta, { attributes: true, attributeFilter: ['content'] })
  query.addEventListener('change', onChange)
  return () => {
    observer.disconnect()
    query.removeEventListener('change', onChange)
  }
}

const renderedScheme = (): ColorScheme => pinnedScheme() ?? (systemQuery().matches ? 'dark' : 'light')

/** The scheme the page renders in, for what can't follow the meta tag in CSS alone. */
export const useColorScheme = () => useSyncExternalStore(subscribeScheme, renderedScheme)
