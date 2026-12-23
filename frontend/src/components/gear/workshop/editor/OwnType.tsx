import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopIdentityInput } from '@/api/workshop'
import type { SupportedLanguage } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { EffectiveGearSchema, PersonalCatalog } from '@/lib/gearSchema'
import type { Attribute } from '@/lib/generatedGearSchema'
import { key } from '../catalog/model'
import { partTypeOptions, path } from './catalog'
import { grid } from './fields'
import { fieldClass, inputClass, mutedClass, secondaryClass } from '../controls'
import { Picker } from './Picker'

type FreeField = NonNullable<WorkshopIdentityInput['freeFields']>[number]

/** Adds to the personal catalog as it is by then, so nothing saved in between is lost. */
type CatalogAddition = (own: PersonalCatalog) => PersonalCatalog

/** Sends an addition to the personal catalog for confirmation and reports when it is saved. */
export type CatalogChange = (add: CatalogAddition, saved: () => void) => void

function label(name: string, language: SupportedLanguage) {
  return { labelDe: name, labels: { de: name, [language]: name } }
}

function valueType(field: Pick<FreeField, 'value' | 'unitGroup'>): string {
  if (field.unitGroup) return 'unit_number'
  if (typeof field.value === 'number') return 'number'
  if (typeof field.value === 'boolean') return 'boolean'
  return 'string'
}

/** A personal part type that inherits the defaults of `parentKey` and has its own text fields. */
export function ownType(
  input: { name: string; parentKey?: string; fields: readonly string[] },
  language: SupportedLanguage,
) {
  const attributes: Attribute[] = input.fields.map(name => ({
    key: key(),
    valueType: 'string',
    ...label(name, language),
  }))
  const type = {
    key: key(),
    ...label(input.name, language),
    ...(input.parentKey ? { parentKey: input.parentKey } : {}),
    ...(attributes.length ? { attributeKeys: attributes.map(field => field.key) } : {}),
  }
  return {
    key: type.key,
    add: (own => ({
      ...own,
      componentTypes: [...(own.componentTypes ?? []), type],
      attributes: [...(own.attributes ?? []), ...attributes],
    })) satisfies CatalogAddition,
  }
}

/**
 * Remembers the names of own fields as fields of the part type, so new parts
 * of that type offer them. Returns the addition and the new key of each field.
 */
export function rememberFields(typeKey: string, fields: readonly FreeField[], language: SupportedLanguage) {
  const keys = new Map<string, string>()
  const attributes: Attribute[] = []
  for (const field of fields) {
    const name = field.label.trim()
    if (!name) continue
    const id = key()
    keys.set(field.key, id)
    attributes.push({
      key: id,
      valueType: valueType(field),
      ...label(name, language),
      ...(field.unitGroup ? { unitGroup: field.unitGroup } : {}),
    })
  }
  return {
    keys,
    add: (own => {
      const prior = own.componentOverrides?.[typeKey]
      return {
        ...own,
        attributes: [...(own.attributes ?? []), ...attributes],
        componentOverrides: {
          ...own.componentOverrides,
          [typeKey]: { ...prior, attributeKeys: [...(prior?.attributeKeys ?? []), ...attributes.map(a => a.key)] },
        },
      }
    }) satisfies CatalogAddition,
  }
}

/** Inline form for a personal part type while adding a part. */
export function OwnTypeForm({
  schema,
  onCreate,
  onCancel,
}: {
  schema: EffectiveGearSchema
  onCreate: (input: { name: string; parentKey?: string; fields: string[] }) => void
  onCancel: () => void
}) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const id = useId()
  const [name, setName] = useState('')
  // The group is the root type the part is listed under; the defaults come from it or one of its subtypes.
  const [group, setGroup] = useState('')
  const [defaults, setDefaults] = useState('')
  const [fields, setFields] = useState('')
  const all = partTypeOptions(schema, language, t)
  const known = new Set(all.map(type => type.key))
  const groups = all.filter(type => !type.parentKey || !known.has(type.parentKey))
  const members = group ? all.filter(type => path(all, type.key).includes(group)) : []
  const parentKey = group ? (members.some(type => type.key === defaults) ? defaults : group) : ''
  const create = () =>
    onCreate({
      name: name.trim(),
      parentKey: parentKey || undefined,
      fields: [
        ...new Set(
          fields
            .split(',')
            .map(field => field.trim())
            .filter(Boolean),
        ),
      ],
    })
  return (
    <fieldset className="min-w-0 space-y-3 rounded-lg border border-neutral-200 p-3 dark:border-neutral-700">
      <legend className="px-1 font-medium">{t('workshop.editor.ownType.title')}</legend>
      <div className={grid}>
        <label className={fieldClass}>
          <span>{t('workshop.editor.ownType.name')}</span>
          <input
            className={inputClass}
            value={name}
            onChange={e => setName(e.target.value)}
            onKeyDown={e => {
              // Enter creates the type instead of submitting the part form around it.
              if (e.key !== 'Enter') return
              e.preventDefault()
              if (name.trim()) create()
            }}
          />
        </label>
        <Picker
          label={t('workshop.editor.ownType.group')}
          value={group}
          empty={t('workshop.editor.ownType.noGroup')}
          options={groups}
          onChange={next => {
            setGroup(next)
            setDefaults('')
          }}
        />
        {members.length > 1 && (
          <Picker
            label={t('workshop.editor.ownType.copyFrom')}
            value={parentKey}
            options={[...members].sort((a, b) => Number(b.key === group) - Number(a.key === group))}
            onChange={setDefaults}
          />
        )}
      </div>
      <label className={fieldClass}>
        <span>{t('workshop.editor.ownType.fields')}</span>
        <input className={inputClass} value={fields} aria-describedby={id} onChange={e => setFields(e.target.value)} />
      </label>
      <p id={id} className={mutedClass}>
        {t('workshop.editor.ownType.help')}
      </p>
      <div className="flex flex-wrap justify-end gap-2">
        <button type="button" className={secondaryClass} onClick={onCancel}>
          {t('gearPages.actions.cancel')}
        </button>
        <button type="button" disabled={!name.trim()} className={secondaryClass} onClick={create}>
          {t('workshop.editor.ownType.create')}
        </button>
      </div>
    </fieldset>
  )
}
