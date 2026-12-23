import { useId, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Plus } from 'lucide-react'
import { LANGUAGE_OPTIONS } from '@/i18n/languages'
import { localizeString, supportedLanguageFrom } from '@/i18n/localizedString'
import type { Attribute, LocalizedString } from '@/lib/generatedGearSchema'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import RecursiveSubfieldRenderer from '@/components/gear/RecursiveSubfieldRenderer'
import { Choice, grid, Section } from '../editor/fields'
import { fieldClass, inputClass, linkButtonClass, mutedClass } from '../controls'
import { fieldOptions } from '../editor/options'
import { Picker } from '../editor/Picker'
import { omit } from './model'

export const danger =
  'cursor-pointer rounded py-1 text-sm text-rose-700 hover:underline focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:text-rose-300'
export function useLabels() {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const label = (item: { key?: string; labelDe: string; labels?: LocalizedString }) => gearSchemaLabel(item, language)
  return { t, language, label, local: (text?: LocalizedString) => localizeString(text, language) }
}

export function Add({ children, onClick }: { children: ReactNode; onClick: () => void }) {
  return (
    <button type="button" className={linkButtonClass} onClick={onClick}>
      <Plus className="size-4" aria-hidden />
      {children}
    </button>
  )
}
export function Remove({ onClick, disabled = false }: { onClick: () => void; disabled?: boolean }) {
  const { t } = useTranslation()
  return (
    <button type="button" className={danger + ' disabled:opacity-50'} onClick={onClick} disabled={disabled}>
      {t('gearPages.actions.remove')}
    </button>
  )
}

export function Name({
  label,
  value,
  onChange,
}: {
  label: string
  value: LocalizedString
  onChange: (labels: LocalizedString) => void
}) {
  const { language, t, local } = useLabels()
  // One name typed once is the name in every language it has and the German fallback, until a translation differs.
  const single = !value.de?.trim() || Object.values(value).every(text => !text || text === value.de)
  const rename = (text: string) =>
    onChange(
      single
        ? { ...Object.fromEntries(Object.keys(value).map(code => [code, text])), de: text, [language]: text }
        : { ...value, [language]: text },
    )
  return (
    <div className="min-w-0 space-y-1">
      <label className={fieldClass}>
        {label}
        <input
          className={inputClass}
          value={value[language] ?? local(value) ?? ''}
          onChange={e => rename(e.target.value)}
        />
      </label>
      <details>
        <summary className={'cursor-pointer text-xs ' + mutedClass}>{t('workshop.catalog.translations')}</summary>
        <div className={grid}>
          {LANGUAGE_OPTIONS.filter(({ code }) => code !== language).map(({ code, nativeLabel }) => (
            <label key={code} className={fieldClass}>
              {nativeLabel}
              <input
                className={inputClass}
                value={value[code] ?? ''}
                onChange={e => {
                  const updated = { ...value, [code]: e.target.value }
                  if (code !== 'de' && !e.target.value) delete updated[code]
                  onChange(updated)
                }}
              />
            </label>
          ))}
        </div>
      </details>
    </div>
  )
}

export function Values({
  options,
  value,
  onChange,
}: {
  options: { key: string; name: string }[]
  value?: string[]
  onChange: (keys: string[]) => void
}) {
  return (
    <div className="grid min-w-0 grid-cols-[repeat(auto-fit,minmax(min(100%,11rem),1fr))] gap-x-3">
      {options.map(o => (
        <Choice
          key={o.key}
          checked={value?.includes(o.key) ?? false}
          onChange={enabled => onChange(enabled ? [...(value ?? []), o.key] : (value ?? []).filter(k => k !== o.key))}
        >
          {o.name}
        </Choice>
      ))}
    </div>
  )
}

export function FieldList({
  schema,
  selected,
  onChange,
  exclude = [],
}: {
  schema: EffectiveGearSchema
  selected?: string[]
  onChange: (keys: string[]) => void
  exclude?: string[]
}) {
  const { t, label, language } = useLabels()
  const list = (selected ?? []).map(k => ({ key: k, attribute: schema.attributes.find(a => a.key === k) }))
  const pool = schema.attributes.filter(
    f => !selected?.includes(f.key) && !exclude.includes(f.key) && f.key !== 'serial_number',
  )
  return (
    <div className="space-y-2">
      {list.map(({ key, attribute }) => (
        <div key={key} className="flex items-center justify-between gap-2">
          <span>{attribute ? label(attribute) : t('workshop.catalog.unknownField')}</span>
          <Remove onClick={() => onChange((selected ?? []).filter(k => k !== key))} />
        </div>
      ))}
      <Picker
        label={t('workshop.catalog.addField')}
        value=""
        options={fieldOptions(schema, pool, language, t)}
        onChange={key => onChange([...(selected ?? []), key])}
      />
    </div>
  )
}
export function Defaults({
  fields,
  value = {},
  schema,
  onChange,
}: {
  fields: Attribute[]
  value?: Record<string, unknown>
  schema: EffectiveGearSchema
  onChange: (values: Record<string, unknown>) => void
}) {
  const { t, language, label } = useLabels()
  const id = useId()
  const fieldLabel = (key: string) => {
    const field = schema.attributes.find(item => item.key === key)
    return field ? label(field) : t('workshop.catalog.unknownField')
  }
  const pool = fields.filter(f => f.key !== 'serial_number' && !(f.key in value))
  const entries = Object.keys(value)
  if (!entries.length && !pool.length) return null
  return (
    <Section title={t('workshop.catalog.defaults')} lazy>
      {entries.map(key => {
        const field = fields.find(f => f.key === key)
        return (
          <div key={key} className="flex min-w-0 flex-wrap items-end gap-3">
            <div className="min-w-0 flex-1 [&_input]:max-w-full">
              {field ? (
                <RecursiveSubfieldRenderer
                  prefix={id}
                  subfields={[{ ...field, showWhen: undefined }]}
                  values={value}
                  depth={0}
                  resolveOptions={key => optionSetOptions(schema, key)}
                  onChange={(k, v) => onChange({ ...value, [k]: v })}
                />
              ) : (
                fieldLabel(key)
              )}
            </div>
            <Remove onClick={() => onChange(omit(value, key))} />
          </div>
        )
      })}
      {pool.length > 0 && (
        <Picker
          label={t('workshop.catalog.addDefault')}
          value=""
          options={fieldOptions(schema, pool, language, t)}
          onChange={key =>
            onChange({ ...value, [key]: pool.find(f => f.key === key)?.valueType === 'boolean' ? false : undefined })
          }
        />
      )}
    </Section>
  )
}
