import { useTranslation } from 'react-i18next'
import { localizeString, supportedLanguageFrom } from '@/i18n/localizedString'
import type { LocalizedString } from '@/lib/generatedGearSchema'
import { gearSchemaLabel } from '@/lib/gearSchemaHelpers'

export function useLabels() {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const label = (item: { key?: string; labelDe: string; labels?: LocalizedString }) => gearSchemaLabel(item, language)
  return { t, language, label, local: (text?: LocalizedString) => localizeString(text, language) }
}
