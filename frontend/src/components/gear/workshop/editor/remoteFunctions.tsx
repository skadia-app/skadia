import { useTranslation } from 'react-i18next'
import type { DisplayOptionValue } from '@/components/gear/inputs/SearchableEnumInput'
import type { SupportedLanguage } from '@/i18n/languages'
import { localizeString, supportedLanguageFrom } from '@/i18n/localizedString'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { gearSchema } from '@/lib/generatedGearSchema'
import { Choice } from './fields'
import { handlebarRemoteType, remoteFunctionsKey } from './remoteValues'

export type RemoteSearchOption = DisplayOptionValue & { aliasFor?: string; suggestedFunctions?: string[] }

/** Both aliases create the same kind of part. Only the dropper alias identifies its function. */
export function withRemoteSearchAliases(
  types: DisplayOptionValue[],
  language: SupportedLanguage,
): RemoteSearchOption[] {
  const remote = types.find(type => type.key === handlebarRemoteType)
  const aliases = gearSchema.componentTypes?.find(type => type.key === handlebarRemoteType)?.workshop?.synonyms
  if (!remote || !aliases?.length) return types
  const name = gearSchemaLabel(remote, language)
  return types.flatMap(type => {
    if (type !== remote) return [type]
    return [
      { ...remote, displayLabel: name, keywords: [...(remote.keywords ?? []), remote.displayLabel ?? ''] },
      ...aliases.map(label => ({
        ...remote,
        key: `${remote.key}:${label.de}`,
        labelDe: label.de,
        labels: label,
        displayLabel: localizeString(label, language),
        detail: name,
        aliasFor: remote.key,
        // The catalog identifies a synonym by its canonical name, independent of display language.
        suggestedFunctions: label.de === 'Dropper-Hebel' ? ['seatpost'] : [],
      })),
    ]
  })
}

export function RemoteFunctionField({
  schema,
  value,
  onChange,
  disabled,
}: {
  schema: EffectiveGearSchema
  value: string[]
  onChange: (value: string[]) => void
  disabled?: boolean
}) {
  const { i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const field = schema.attributes.find(item => item.key === remoteFunctionsKey)
  if (!field) return null
  const options = optionSetOptions(schema, field.optionSetKey)
  return (
    <fieldset className="min-w-0" disabled={disabled} data-error="field">
      <legend className="text-sm font-medium">{gearSchemaLabel(field, language)}</legend>
      <div className="flex flex-wrap gap-x-4">
        {options.map(option => (
          <Choice
            key={option.key}
            checked={value.includes(option.key)}
            onChange={checked => onChange(checked ? [...value, option.key] : value.filter(key => key !== option.key))}
          >
            {gearSchemaLabel(option, language)}
          </Choice>
        ))}
      </div>
    </fieldset>
  )
}
