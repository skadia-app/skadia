import i18n from 'i18next'
import { initReactI18next } from 'react-i18next'
import en from './locales/en.json'
import deUrl from './locales/de.json?url'
import esUrl from './locales/es.json?url'
import frUrl from './locales/fr.json?url'
import itUrl from './locales/it.json?url'
import { FALLBACK_LANGUAGE, isSupportedLanguage, type SupportedLanguage } from './languages'
import { resolveInitialLanguage, storeLanguage } from './languagePreference'

export function syncDocumentLanguage(language: string): void {
  if (typeof document === 'undefined') return

  const baseLanguage = language.split('-')[0] ?? ''
  document.documentElement.lang = isSupportedLanguage(baseLanguage) ? baseLanguage : FALLBACK_LANGUAGE
}

// Keep English in the initial bundle so a failed catalog request always has a usable fallback.
i18n.on('languageChanged', syncDocumentLanguage)
void i18n.use(initReactI18next).init({
  fallbackLng: FALLBACK_LANGUAGE,
  lng: FALLBACK_LANGUAGE,
  interpolation: { escapeValue: false },
  resources: { en: { translation: en } },
})

// Fetch hashed assets instead of importing modules so a failed download can be retried in this tab.
const urls = { de: deUrl, es: esUrl, fr: frUrl, it: itUrl }
const pending = new Map<SupportedLanguage, Promise<void>>()
let requestedLanguage = resolveInitialLanguage()
let latestChoice = 0

/** New accounts use the chosen language even while its catalog is unavailable. */
export function getRequestedLanguage() {
  return requestedLanguage
}

let failedLanguage: SupportedLanguage | null = null
const listeners = new Set<() => void>()

export function subscribeToLanguageFailure(listener: () => void) {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

export function getFailedLanguage() {
  return failedLanguage
}

export function dismissLanguageFailure() {
  reportFailure(null)
}

function reportFailure(language: SupportedLanguage | null) {
  failedLanguage = language
  for (const listener of listeners) listener()
}

async function download(language: keyof typeof urls) {
  const response = await fetch(urls[language], { signal: AbortSignal.timeout(10000) })
  if (!response.ok) throw new Error(`Catalog request failed (${response.status})`)
  const catalog = await response.json()
  if (typeof catalog?.common?.language !== 'string') throw new Error('Invalid language catalog')
  i18n.addResourceBundle(language, 'translation', catalog)
}

async function applyLanguage(language: SupportedLanguage) {
  const choice = ++latestChoice
  reportFailure(null)
  if (language !== 'en' && !i18n.hasResourceBundle(language, 'translation')) {
    let request = pending.get(language)
    if (!request) {
      request = download(language).finally(() => pending.delete(language))
      pending.set(language, request)
    }
    try {
      await request
    } catch {
      if (choice === latestChoice) reportFailure(language)
      return
    }
  }
  if (choice === latestChoice) await i18n.changeLanguage(language)
}

export const initialLanguageReady = applyLanguage(requestedLanguage)

/** Persist the intent even when offline, so the next startup retries the user's choice. */
export function setLanguagePreference(language: SupportedLanguage): Promise<void> {
  requestedLanguage = language
  storeLanguage(language)
  return applyLanguage(language)
}

export { i18n }
