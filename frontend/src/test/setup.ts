import '@testing-library/jest-dom/vitest'
import { beforeEach } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { LANGUAGE_STORAGE_KEY } from '@/i18n/languagePreference'

beforeEach(async () => {
  window.localStorage.removeItem(LANGUAGE_STORAGE_KEY)
  await i18n.changeLanguage('de')
})
