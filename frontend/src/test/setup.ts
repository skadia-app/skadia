import '@testing-library/jest-dom/vitest'
import { beforeEach } from 'vitest'
import { resources } from '@/i18n/resources'
import { i18n } from '@/i18n/i18n'
import { LANGUAGE_STORAGE_KEY } from '@/i18n/languagePreference'

// Tests also exercise direct, synchronous i18next language changes.
for (const [language, catalog] of Object.entries(resources)) {
  i18n.addResourceBundle(language, 'translation', catalog)
}

beforeEach(async () => {
  window.localStorage.removeItem(LANGUAGE_STORAGE_KEY)
  await i18n.changeLanguage('de')
})
