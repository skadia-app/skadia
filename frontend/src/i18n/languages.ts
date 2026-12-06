export const SUPPORTED_LANGUAGES = ['de', 'en', 'fr', 'it', 'es'] as const

export type SupportedLanguage = (typeof SUPPORTED_LANGUAGES)[number]

/** Language used when no preference matches and for catalog keys missing in the active language. */
export const FALLBACK_LANGUAGE: SupportedLanguage = 'en'

export interface LanguageOption {
  code: SupportedLanguage
  locale: string
  label: string
  nativeLabel: string
  flagCountryCode: string
}

export const LANGUAGE_OPTIONS: LanguageOption[] = [
  { code: 'de', locale: 'de-DE', label: 'German', nativeLabel: 'Deutsch', flagCountryCode: 'DE' },
  { code: 'en', locale: 'en-US', label: 'English', nativeLabel: 'English', flagCountryCode: 'US' },
  { code: 'fr', locale: 'fr-FR', label: 'French', nativeLabel: 'Français', flagCountryCode: 'FR' },
  { code: 'it', locale: 'it-IT', label: 'Italian', nativeLabel: 'Italiano', flagCountryCode: 'IT' },
  { code: 'es', locale: 'es-ES', label: 'Spanish', nativeLabel: 'Español', flagCountryCode: 'ES' },
]

export function isSupportedLanguage(value: string): value is SupportedLanguage {
  return (SUPPORTED_LANGUAGES as readonly string[]).includes(value)
}

export function localeForLanguage(language: SupportedLanguage): string {
  const option =
    LANGUAGE_OPTIONS.find(candidate => candidate.code === language) ??
    LANGUAGE_OPTIONS.find(candidate => candidate.code === FALLBACK_LANGUAGE)
  return option?.locale ?? 'en-US'
}

export function getLanguageAccessibleName(option: Pick<LanguageOption, 'label' | 'nativeLabel'>): string {
  return option.nativeLabel === option.label ? option.label : `${option.nativeLabel}, ${option.label}`
}
