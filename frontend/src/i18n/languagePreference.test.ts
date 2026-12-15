import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { resources } from './resources'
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
    vi.unstubAllGlobals()
  })

  it('starts the i18n instance in the saved language', async () => {
    window.localStorage.setItem(LANGUAGE_STORAGE_KEY, 'fr')
    vi.resetModules()

    const fetchCatalog = vi.fn(async () => Response.json(resources.fr))
    vi.stubGlobal('fetch', fetchCatalog)
    const fresh = await import('./i18n')
    await fresh.initialLanguageReady
    expect(fetchCatalog).toHaveBeenCalledTimes(1)
    expect(fetchCatalog.mock.calls[0]).toEqual([expect.stringContaining('fr.json'), expect.anything()])

    expect(fresh.i18n.language).toBe('fr')
  })
})

describe('on-demand language changes', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  async function startInEnglish() {
    window.localStorage.setItem(LANGUAGE_STORAGE_KEY, 'en')
    vi.resetModules()
    const runtime = await import('./i18n')
    await runtime.initialLanguageReady
    return runtime
  }

  it('shares requests and keeps the last choice when an older request finishes late', async () => {
    let release!: (response: Response) => void
    const slow = new Promise<Response>(resolve => {
      release = resolve
    })
    const fetchCatalog = vi.fn().mockReturnValueOnce(slow).mockResolvedValueOnce(Response.json(resources.es))
    vi.stubGlobal('fetch', fetchCatalog)
    const runtime = await startInEnglish()
    expect(fetchCatalog).not.toHaveBeenCalled()
    const first = runtime.setLanguagePreference('fr')
    expect(runtime.getRequestedLanguage()).toBe('fr')
    expect(runtime.i18n.language).toBe('en')
    const duplicate = runtime.setLanguagePreference('fr')
    await runtime.setLanguagePreference('es')
    release(Response.json(resources.fr))
    await Promise.all([first, duplicate])
    expect(runtime.i18n.t('common.language')).toBe('Idioma')
    expect(document.documentElement.lang).toBe('es')
    expect(readStoredLanguage()).toBe('es')
    await runtime.setLanguagePreference('fr')
    expect(fetchCatalog).toHaveBeenCalledTimes(2)
    expect(runtime.i18n.language).toBe('fr')
  })

  it('ignores a late failure after switching back to a loaded language', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new Error('offline')))
    const runtime = await startInEnglish()
    await Promise.all([runtime.setLanguagePreference('de'), runtime.setLanguagePreference('en')])
    expect(runtime.getFailedLanguage()).toBeNull()
    expect(runtime.i18n.language).toBe('en')
    expect(readStoredLanguage()).toBe('en')
  })

  it('keeps a working translation on failure and retries the same language', async () => {
    const fetchCatalog = vi
      .fn()
      .mockResolvedValueOnce(new Response(null, { status: 503 }))
      .mockResolvedValueOnce(Response.json(resources.it))
    vi.stubGlobal('fetch', fetchCatalog)
    const runtime = await startInEnglish()
    await runtime.setLanguagePreference('it')
    expect(runtime.getFailedLanguage()).toBe('it')
    expect(runtime.getRequestedLanguage()).toBe('it')
    runtime.dismissLanguageFailure()
    expect(runtime.getFailedLanguage()).toBeNull()
    expect(runtime.i18n.t('common.language')).toBe('Language')
    await runtime.setLanguagePreference('it')
    expect(runtime.getFailedLanguage()).toBeNull()
    expect(runtime.i18n.t('common.language')).toBe('Lingua')
    expect(fetchCatalog).toHaveBeenCalledTimes(2)
  })
})
