import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n, setLanguagePreference } from './i18n'
import {
  detectBrowserLanguage,
  LANGUAGE_STORAGE_KEY,
  readStoredLanguage,
  resolveInitialLanguage,
} from './languagePreference'

function mockBrowserLanguages(languages: string[]) {
  vi.spyOn(window.navigator, 'languages', 'get').mockReturnValue(languages)
}

describe('detectBrowserLanguage', () => {
  it('picks the first supported language in preference order', () => {
    expect(detectBrowserLanguage(['pt-BR', 'fr-CA', 'en-US'])).toBe('fr')
  })

  it('matches case-insensitively on the base subtag', () => {
    expect(detectBrowserLanguage(['IT-it'])).toBe('it')
  })

  it('returns null when no preferred language is supported', () => {
    expect(detectBrowserLanguage(['pt-BR', 'ja'])).toBeNull()
    expect(detectBrowserLanguage([])).toBeNull()
  })
})

describe('resolveInitialLanguage', () => {
  beforeEach(() => {
    window.localStorage.removeItem(LANGUAGE_STORAGE_KEY)
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('prefers the saved language over the browser language', () => {
    window.localStorage.setItem(LANGUAGE_STORAGE_KEY, 'es')
    mockBrowserLanguages(['fr-FR'])

    expect(resolveInitialLanguage()).toBe('es')
  })

  it('uses the browser language when nothing is saved', () => {
    mockBrowserLanguages(['pt-BR', 'it-IT'])

    expect(resolveInitialLanguage()).toBe('it')
  })

  it('falls back to English when neither is supported', () => {
    mockBrowserLanguages(['pt-BR'])

    expect(resolveInitialLanguage()).toBe('en')
  })

  it('falls back to English when the browser reports no languages', () => {
    mockBrowserLanguages([])

    expect(resolveInitialLanguage()).toBe('en')
  })

  it('keeps a saved German preference over an unsupported or English browser language', () => {
    window.localStorage.setItem(LANGUAGE_STORAGE_KEY, 'de')

    mockBrowserLanguages(['pt-BR'])
    expect(resolveInitialLanguage()).toBe('de')

    mockBrowserLanguages(['en-US'])
    expect(resolveInitialLanguage()).toBe('de')
  })

  it('ignores an unsupported saved value', () => {
    window.localStorage.setItem(LANGUAGE_STORAGE_KEY, 'pt')
    mockBrowserLanguages(['en-GB'])

    expect(readStoredLanguage()).toBeNull()
    expect(resolveInitialLanguage()).toBe('en')
  })

  it('falls back when storage access throws', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('denied')
    })
    mockBrowserLanguages(['fr'])

    expect(resolveInitialLanguage()).toBe('fr')
  })
})

describe('setLanguagePreference', () => {
  beforeEach(() => {
    window.localStorage.removeItem(LANGUAGE_STORAGE_KEY)
  })

  it('switches the active language and saves it for the next startup', async () => {
    await setLanguagePreference('it')

    expect(i18n.language).toBe('it')
    expect(window.localStorage.getItem(LANGUAGE_STORAGE_KEY)).toBe('it')
    expect(resolveInitialLanguage()).toBe('it')
  })
})

describe('startup after reload', () => {
  afterEach(() => {
    vi.resetModules()
  })

  it('starts the i18n instance in the saved language', async () => {
    window.localStorage.setItem(LANGUAGE_STORAGE_KEY, 'fr')
    vi.resetModules()

    const fresh = await import('./i18n')

    expect(fresh.i18n.language).toBe('fr')
  })
})
