import { FALLBACK_LANGUAGE, isSupportedLanguage, type SupportedLanguage } from './languages'

// A UI preference, not account data: it intentionally survives logout so the
// sign-in page keeps the last used language.
export const LANGUAGE_STORAGE_KEY = 'skadia-language'

export function readStoredLanguage(): SupportedLanguage | null {
  try {
    const stored = window.localStorage.getItem(LANGUAGE_STORAGE_KEY)
    return stored !== null && isSupportedLanguage(stored) ? stored : null
  } catch {
    // Storage can be unavailable (privacy mode, sandboxed frames).
    return null
  }
}

export function storeLanguage(language: SupportedLanguage): void {
  try {
    window.localStorage.setItem(LANGUAGE_STORAGE_KEY, language)
  } catch {
    // Persistence is best-effort; the in-memory language still applies.
  }
}

/** First supported base language in the browser's preference order, or null. */
export function detectBrowserLanguage(
  preferred: readonly string[] = typeof navigator === 'undefined' ? [] : (navigator.languages ?? [navigator.language]),
): SupportedLanguage | null {
  for (const tag of preferred) {
    const base = tag?.split('-')[0]?.toLowerCase() ?? ''
    if (isSupportedLanguage(base)) return base
  }
  return null
}

/**
 * Startup language: saved preference, then browser language, then English.
 *
 * The saved preference is written when the user picks a language (public
 * pages or in-app selector) and whenever the signed-in user's profile locale
 * is applied. Once signed in, the profile locale is authoritative and
 * overrides whatever was selected before login.
 */
export function resolveInitialLanguage(): SupportedLanguage {
  return readStoredLanguage() ?? detectBrowserLanguage() ?? FALLBACK_LANGUAGE
}
