import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { remoteFunctionsKey } from './editor/remoteValues'
import { fieldValueText } from './partFields'

/** What this particular installation recorded, including an explicit empty choice. */
export function RemoteSelection({ values }: { values: string[] }) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const schema = useGearSchema()
  const field = schema.attributes.find(item => item.key === remoteFunctionsKey)
  if (!field) return null
  const text = fieldValueText(values, field, key => optionSetOptions(schema, key), t, language)
  return (
    <span className="inline-flex flex-wrap gap-x-2">
      <span className="text-neutral-600 dark:text-neutral-400">{gearSchemaLabel(field, language)}</span>
      <span>{text || '—'}</span>
    </span>
  )
}
