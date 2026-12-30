import { useState, type ReactNode } from 'react'
import { ChevronRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { WorkshopSlot } from '@/lib/generatedGearSchema'
import { bikePositionLabel, slotLabel } from '../partPresentation'
import { isCrankArmSide } from './bikePositions'
import { i18n } from '@/i18n/i18n'
import type { WorkshopRow } from '@/api/workshop'
import type { Draft, Plan } from './plan'
import { holderOf, lookup, nameOf, targetKey } from '../rows'
import { duplicateNames, useGearNameDetails } from '../equipmentNames'
import { fieldClass, mutedClass, inputClass } from '../controls'
import { decimalPattern } from '@/lib/decimalInput'
import { DecimalReading } from '../../inputs/DecimalReading'

export const grid = 'grid grid-cols-[repeat(auto-fit,minmax(min(100%,13rem),1fr))] gap-3'

export interface FieldsProps {
  schema: EffectiveGearSchema
  draft: Draft
  plan: Plan
  update: (changes: Partial<Draft>) => void
}
export function rowTitle(row: WorkshopRow) {
  return [nameOf(row), row.model].filter(Boolean).join(' · ')
}

/** Titles for a choice of rows; equipment of the same title is told apart, e.g. by the purchase dates. */
export function useRowTitles(rows: readonly WorkshopRow[]) {
  const details = useGearNameDetails(rows)
  const shared = duplicateNames(rows.map(row => ({ id: targetKey(row.target), name: rowTitle(row) })))
  return (row: WorkshopRow) => {
    const detail =
      row.target.kind === 'gear' && shared.has(targetKey(row.target)) ? details.get(row.target.id) : undefined
    return detail ? `${rowTitle(row)} · ${detail}` : rowTitle(row)
  }
}

/**
 * A part as a choice in a list: name and number with where it is, so that
 * parts of the same name stay apart.
 */
export function placedTitle(row: WorkshopRow, rows: readonly WorkshopRow[], stock: string) {
  if (row.target.kind !== 'part') return nameOf(row)
  const holder = holderOf(row.at)
  const place = lookup(rows, holder)
  const side =
    isCrankArmSide(row.at.bikePosition) && bikePositionLabel(row.at.bikePosition, supportedLanguageFrom(i18n.language))
  return [nameOf(row), side, place ? nameOf(place) : holder ? undefined : stock].filter(Boolean).join(' · ')
}

export function Choice({
  checked,
  onChange,
  children,
}: {
  checked: boolean
  onChange: (b: boolean) => void
  children: ReactNode
}) {
  return (
    <label className="flex items-start gap-2 py-1 text-sm">
      <input
        type="checkbox"
        className="mt-0.5 size-4 shrink-0 accent-accent-DEFAULT"
        checked={checked}
        onChange={e => onChange(e.target.checked)}
      />
      {children}
    </label>
  )
}

export function Section({
  title,
  summary,
  open = false,
  lazy,
  children,
}: {
  title: string
  summary?: ReactNode
  /** Whether it starts opened. It also opens once this becomes true, e.g. for a problem inside. */
  open?: boolean
  /** Renders the content from the first opening on, for long lists. It stays then: its fields are still checked. */
  lazy?: boolean
  children: ReactNode
}) {
  const [opened, setOpened] = useState(open)
  const [rendered, setRendered] = useState(open || !lazy)
  const [wanted, setWanted] = useState(open)
  if (open !== wanted) {
    setWanted(open)
    if (open) setOpened(true)
  }
  if (opened && !rendered) setRendered(true)
  return (
    <details
      className="min-w-0 border-t border-neutral-200 dark:border-neutral-700"
      open={opened}
      onToggle={event => event.target === event.currentTarget && setOpened(event.currentTarget.open)}
    >
      <summary className="flex cursor-pointer list-none items-center gap-2 py-3 text-sm focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
        {/* Follows its own section: an open section around it must not turn the arrow. */}
        <ChevronRight className={`size-4 shrink-0 ${opened ? 'rotate-90' : 'rtl:rotate-180'}`} aria-hidden />
        <span className="font-medium">{title}</span>
        {summary && <span className={'ml-auto max-w-[52%] text-right ' + mutedClass}>{summary}</span>}
      </summary>
      {rendered && <div className="min-w-0 space-y-3 pb-4">{children}</div>}
    </details>
  )
}

export function SelectField({
  label,
  value,
  onChange,
  children,
}: {
  label: string
  value: string
  onChange: (value: string) => void
  children: ReactNode
}) {
  return (
    <label className={fieldClass}>
      <span>{label}</span>
      <select className={inputClass} value={value} onChange={e => onChange(e.target.value)}>
        {children}
      </select>
    </label>
  )
}

/** The name of a position on its holder; one on a mounted assembly says where, e.g. "Brake rotor, front". */
export function useSlotTitle(schema: EffectiveGearSchema) {
  const { i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  return (slot: WorkshopSlot, parent?: WorkshopRow) => slotLabel(schema, slot, language, parent?.at.slot)
}

/** The amount of a fill with its unit. */
export function VolumeField({
  value,
  onChange,
  required,
}: {
  value: { volume?: string; unit?: string }
  onChange: (change: { volume?: string; unit?: string }) => void
  required?: boolean
}) {
  const { t } = useTranslation()
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_auto] items-end gap-2">
      <label className={fieldClass}>
        {t('workshop.editor.volume')}
        <input
          className={inputClass}
          inputMode="decimal"
          pattern={decimalPattern}
          required={required}
          value={value.volume ?? ''}
          onChange={e => onChange({ volume: e.target.value })}
        />
        <DecimalReading text={value.volume} />
      </label>
      <SelectField label={t('unitNumberInput.unit')} value={value.unit ?? 'ml'} onChange={unit => onChange({ unit })}>
        <option>ml</option>
        <option>l</option>
      </SelectField>
    </div>
  )
}
