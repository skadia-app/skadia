import { LANGUAGE_STORAGE_KEY } from '@/i18n/languagePreference'

// Runs before the i18n instance is created: the jsdom browser language is
// English, but modules that translate when they are imported expect German
// (tests assert German strings). Currently: lib/surfaceConstants,
// lib/reprocessScopes, lib/libraryLabels, lib/routeModifierLabels and
// lib/sportOptions (SPORT_OPTIONS). Tracked in #188.
window.localStorage.setItem(LANGUAGE_STORAGE_KEY, 'de')
