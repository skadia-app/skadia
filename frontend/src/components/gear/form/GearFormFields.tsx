import type { ComponentProps } from 'react'
import { useTranslation } from 'react-i18next'
import { modifierLabel, type SportModifierKey } from '@/lib/sportModifiers'
import { GearApplicableModifierKeys as GEAR_DEFAULT_MODIFIER_KEYS } from '@/lib/generatedGearApplicableModifiers'
import { fieldClass, inputClass, linkButtonClass, secondaryClass } from '../workshop/controls'
import type { GearPredicateRow, ModifierChoice } from '../sportPredicateRows'
import type { GearModifierValues } from './gearFormModel'

/** Text and date fields share the form's label, spacing and input styling. */
export function GearTextField({
  label,
  onChange,
  ...input
}: {
  label: string
  onChange: (value: string) => void
  value: string
} & Pick<ComponentProps<'input'>, 'id' | 'type' | 'required' | 'placeholder'>) {
  return (
    <div className={fieldClass}>
      <label htmlFor={input.id}>{label}</label>
      <input type="text" {...input} onChange={event => onChange(event.target.value)} className={inputClass} />
    </div>
  )
}

export function GearDefaultSports({
  rows,
  duplicates,
  options,
  onUpdate,
  onRemove,
  onAdd,
}: {
  rows: GearPredicateRow[]
  duplicates: Set<string>
  options: { value: string; label: string }[]
  onUpdate: (index: number, patch: Partial<GearPredicateRow>) => void
  onRemove: (index: number) => void
  onAdd: () => void
}) {
  const { t } = useTranslation()
  return (
    <div role="group" aria-labelledby="gear-default-sports" className="space-y-2">
      <p id="gear-default-sports" className="text-sm font-medium">
        {t('gearPages.form.defaultSports')}
      </p>
      <div className="space-y-2">
        {rows.map((row, index) => {
          const duplicated = duplicates.has(row.id)
          return (
            <div key={row.id} className="space-y-1">
              <div className="grid grid-cols-1 lg:grid-cols-[minmax(0,2fr)_repeat(3,minmax(7rem,0.8fr))_auto] gap-2 items-end">
                <label className={fieldClass}>
                  {t('gearPages.form.sportType')}
                  <select
                    aria-label={t('gearPages.form.defaultSportAria', { index: index + 1 })}
                    value={row.sportKey}
                    onChange={e => onUpdate(index, { sportKey: e.target.value })}
                    aria-invalid={duplicated}
                    className={inputClass}
                  >
                    {options.map(option => (
                      <option key={option.value} value={option.value}>
                        {option.label}
                      </option>
                    ))}
                  </select>
                </label>
                {GEAR_DEFAULT_MODIFIER_KEYS.map(key => (
                  <ModifierSelect
                    key={key}
                    label={modifierLabel(key)}
                    ariaLabel={t('gearPages.form.defaultModifierAria', {
                      index: index + 1,
                      label: modifierLabel(key),
                    })}
                    value={row.modifiers[key] ?? 'any'}
                    onChange={value =>
                      onUpdate(index, {
                        modifiers: { ...row.modifiers, [key]: value },
                      })
                    }
                  />
                ))}
                <button
                  type="button"
                  aria-label={t('gearPages.form.removeDefaultAria', { index: index + 1 })}
                  onClick={() => onRemove(index)}
                  className={secondaryClass}
                >
                  {t('gearPages.actions.remove')}
                </button>
              </div>
              {duplicated && (
                <p className="text-xs text-rose-600 dark:text-rose-400">{t('gearPages.form.duplicateDefault')}</p>
              )}
            </div>
          )
        })}
        <button type="button" data-edits onClick={onAdd} className={linkButtonClass}>
          {t('gearPages.form.addDefault')}
        </button>
      </div>
    </div>
  )
}

export function GearModifierToggles({
  values,
  onChange,
}: {
  values: GearModifierValues
  onChange: (key: SportModifierKey, value: boolean) => void
}) {
  const { t } = useTranslation()
  return (
    <fieldset className="rounded-lg border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/40 px-3 py-3">
      <legend className="px-1 text-sm font-medium">{t('gearPages.form.features')}</legend>
      <div className="flex flex-wrap gap-x-5 gap-y-2">
        {GEAR_DEFAULT_MODIFIER_KEYS.map(key => (
          <label key={key} className="inline-flex items-center gap-2 text-sm cursor-pointer">
            <input
              type="checkbox"
              checked={values[key] === true}
              onChange={e => onChange(key, e.target.checked)}
              className="h-4 w-4 rounded border-neutral-300 text-accent-DEFAULT focus:ring-2 focus:ring-accent-DEFAULT"
            />
            <span>{modifierLabel(key)}</span>
          </label>
        ))}
      </div>
    </fieldset>
  )
}

function ModifierSelect({
  label,
  ariaLabel,
  value,
  onChange,
}: {
  label: string
  ariaLabel: string
  value: ModifierChoice
  onChange: (value: ModifierChoice) => void
}) {
  const { t } = useTranslation()
  return (
    <label className={fieldClass}>
      {label}
      <select
        aria-label={ariaLabel}
        value={value}
        onChange={e => onChange(e.target.value as ModifierChoice)}
        className={inputClass}
      >
        <option value="any">{t('gearPages.form.modifierAny')}</option>
        <option value="true">{t('gearPages.form.yes')}</option>
        <option value="false">{t('gearPages.form.no')}</option>
      </select>
    </label>
  )
}
