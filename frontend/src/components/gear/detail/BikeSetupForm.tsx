import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { BikeSetupCreatePayload, BikeSetupUpdatePayload } from '@/api/gear'
import type { BikeSetup } from '@/api/types'
import DecimalInput from '../inputs/DecimalInput'
import UnitNumberInput from '../inputs/UnitNumberInput'
import { NumberField } from '../workshop/NumberField'
import { parseSignedDecimal } from '@/lib/decimalInput'
import { technicalNumber } from '@/lib/technicalUnits'
import {
  bikeSetupFields,
  serializeSetupSection,
  serializeSuspension,
  serializeTires,
  springRateUnits,
  type SuspensionFields,
} from './bikeSetupFields'

export default function BikeSetupForm({
  setup,
  onSave,
  onCancel,
  isSaving,
}: {
  setup?: BikeSetup
  onSave: (data: BikeSetupCreatePayload | BikeSetupUpdatePayload) => void
  onCancel: () => void
  isSaving?: boolean
}) {
  const { t, i18n } = useTranslation()
  const [name, setName] = useState(setup?.name ?? '')
  const [riderWeight, setRiderWeight] = useState(setup?.rider_weight_kg?.toString() ?? '')
  const [intendedUse, setIntendedUse] = useState(setup?.intended_use ?? '')
  const [notes, setNotes] = useState(setup?.notes ?? '')
  const [isActive, setIsActive] = useState(setup?.is_active ?? false)
  const [captureComponents, setCaptureComponents] = useState(false)

  // A refetch must not change the unit associated with a width already in the draft.
  const [initialTires] = useState(setup?.tires)
  const [fields, setFields] = useState(() => bikeSetupFields(setup, i18n.language))
  function field<S extends keyof typeof fields>(section: S, key: keyof (typeof fields)[S]) {
    return {
      value: fields[section][key],
      onChange: (value: string) => setFields(prev => ({ ...prev, [section]: { ...prev[section], [key]: value } })),
    }
  }

  const sample = (value: number) => technicalNumber(value, i18n.language, false)
  const springTypes = [
    { value: '', label: t('gearPages.common.notSet') },
    { value: 'air', label: t('gearPages.setups.springAir') },
    { value: 'coil', label: t('gearPages.setups.springCoil') },
  ]

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!name.trim()) return

    onSave({
      name: name.trim(),
      rider_weight_kg: riderWeight ? Number(riderWeight) : null,
      intended_use: intendedUse.trim() || null,
      notes: notes.trim() || null,
      is_active: isActive,
      // On update, false deletes the snapshot. Only request a fresh capture when selected.
      ...(setup && !captureComponents ? {} : { capture_components: captureComponents }),
      suspension_front: serializeSuspension(fields.suspension_front),
      suspension_rear: serializeSuspension(fields.suspension_rear),
      tires: serializeTires(fields.tires, initialTires),
      contact_points: serializeSetupSection(fields.contact_points),
      brakes: serializeSetupSection(fields.brakes),
      drivetrain: serializeSetupSection(fields.drivetrain),
    })
  }

  return (
    <form onSubmit={handleSubmit} className="space-y-3 mb-4">
      <div className="grid grid-cols-2 gap-3">
        <div className="col-span-2">
          <label className="block text-xs text-neutral-500 mb-1">{t('gearPages.form.nameRequired')}</label>
          <input
            type="text"
            value={name}
            onChange={e => setName(e.target.value)}
            required
            placeholder={t('gearPages.setups.placeholders.name')}
            className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
          />
        </div>
        <label className="block">
          <span className="block text-xs text-neutral-500 mb-1">{t('gearPages.setups.riderWeightKg')}</span>
          <NumberField value={riderWeight} onChange={setRiderWeight} placeholder="75" className={fieldClass} />
        </label>
        <SetupField
          label={t('gearPages.setups.intendedUse')}
          value={intendedUse}
          onChange={setIntendedUse}
          placeholder={t('gearPages.setups.placeholders.intendedUse')}
        />
      </div>

      <SetupSection label={t('gearPages.setups.frontSuspension')}>
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
          <SelectField
            label={t('gearPages.setups.springType')}
            {...field('suspension_front', 'spring_type')}
            options={springTypes}
          />
          <SetupField
            label={t('gearPages.setups.travelMm')}
            {...field('suspension_front', 'travel_mm')}
            placeholder="150"
          />
          <SpringFields
            fields={fields.suspension_front}
            update={changes =>
              setFields(prev => ({ ...prev, suspension_front: { ...prev.suspension_front, ...changes } }))
            }
            pressurePlaceholder="65"
          />
          <SetupField
            label={t('gearPages.setups.sagPercent')}
            {...field('suspension_front', 'sag_pct')}
            placeholder="25"
          />
          <SetupField label={t('gearPages.setups.lsrClicks')} {...field('suspension_front', 'lsr')} placeholder="8" />
          <SetupField label={t('gearPages.setups.hsrClicks')} {...field('suspension_front', 'hsr')} placeholder="3" />
          <SetupField label={t('gearPages.setups.lscClicks')} {...field('suspension_front', 'lsc')} placeholder="5" />
          <SetupField label={t('gearPages.setups.hscClicks')} {...field('suspension_front', 'hsc')} placeholder="2" />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.rearSuspension')}>
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
          <SelectField
            label={t('gearPages.setups.springType')}
            {...field('suspension_rear', 'spring_type')}
            options={springTypes}
          />
          <SetupField
            label={t('gearPages.setups.travelMm')}
            {...field('suspension_rear', 'travel_mm')}
            placeholder="140"
          />
          <SpringFields
            fields={fields.suspension_rear}
            update={changes =>
              setFields(prev => ({ ...prev, suspension_rear: { ...prev.suspension_rear, ...changes } }))
            }
            pressurePlaceholder="180"
          />
          <SetupField
            label={t('gearPages.setups.sagPercent')}
            {...field('suspension_rear', 'sag_pct')}
            placeholder="30"
          />
          <SetupField label={t('gearPages.setups.lsrClicks')} {...field('suspension_rear', 'lsr')} placeholder="6" />
          <SetupField label={t('gearPages.setups.hsrClicks')} {...field('suspension_rear', 'hsr')} placeholder="2" />
          <SetupField label={t('gearPages.setups.lscClicks')} {...field('suspension_rear', 'lsc')} placeholder="4" />
          <SetupField label={t('gearPages.setups.hscClicks')} {...field('suspension_rear', 'hsc')} placeholder="1" />
          <SelectField
            label={t('gearPages.setups.flipchipPosition')}
            {...field('suspension_rear', 'flipchip_position')}
            options={[
              { value: '', label: t('gearPages.common.notSet') },
              { value: 'high', label: t('gearPages.setups.flipchip.high') },
              { value: 'low', label: t('gearPages.setups.flipchip.low') },
            ]}
          />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.tires')}>
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
          <SetupField
            label={t('gearPages.setups.frontModel')}
            {...field('tires', 'front_model')}
            placeholder={t('gearPages.setups.placeholders.tireModel')}
          />
          <SetupField
            label={t('gearPages.setups.frontWidthIn')}
            {...field('tires', 'front_width_in')}
            placeholder={sample(2.5)}
          />
          <SetupField
            label={t('gearPages.setups.frontPressureBar')}
            {...field('tires', 'front_pressure_bar')}
            placeholder={sample(1.7)}
          />
          <SetupField
            label={t('gearPages.setups.rearModel')}
            {...field('tires', 'rear_model')}
            placeholder={t('gearPages.setups.placeholders.tireModel')}
          />
          <SetupField
            label={t('gearPages.setups.rearWidthIn')}
            {...field('tires', 'rear_width_in')}
            placeholder={sample(2.4)}
          />
          <SetupField
            label={t('gearPages.setups.rearPressureBar')}
            {...field('tires', 'rear_pressure_bar')}
            placeholder={sample(1.8)}
          />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.contactPoints')}>
        <div className="grid grid-cols-2 gap-2">
          <SetupField
            label={t('gearPages.setups.saddleHeightMm')}
            {...field('contact_points', 'saddle_height_mm')}
            placeholder="720"
          />
          <SetupField
            label={t('gearPages.setups.saddleModel')}
            {...field('contact_points', 'saddle_model')}
            placeholder={t('gearPages.setups.placeholders.saddleModel')}
          />
          <SetupField
            label={t('gearPages.setups.stemLengthMm')}
            {...field('contact_points', 'stem_length_mm')}
            placeholder="50"
          />
          <SetupField
            label={t('gearPages.setups.handlebarWidthMm')}
            {...field('contact_points', 'handlebar_width_mm')}
            placeholder="780"
          />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.brakes')}>
        <div className="grid grid-cols-2 gap-2">
          <SetupField
            label={t('gearPages.setups.frontPadType')}
            {...field('brakes', 'front_pad_type')}
            placeholder={t('gearPages.setups.placeholders.padType')}
          />
          <SetupField
            label={t('gearPages.setups.frontRotorMm')}
            {...field('brakes', 'front_rotor_mm')}
            placeholder="203"
          />
          <SetupField
            label={t('gearPages.setups.rearPadType')}
            {...field('brakes', 'rear_pad_type')}
            placeholder={t('gearPages.setups.placeholders.padType')}
          />
          <SetupField
            label={t('gearPages.setups.rearRotorMm')}
            {...field('brakes', 'rear_rotor_mm')}
            placeholder="180"
          />
        </div>
      </SetupSection>

      <SetupSection label={t('gearPages.setups.drivetrain')}>
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
          <SetupField label={t('gearPages.setups.chainring')} {...field('drivetrain', 'chainring')} placeholder="32T" />
          <SetupField
            label={t('gearPages.setups.cassette')}
            {...field('drivetrain', 'cassette')}
            placeholder="10-52T"
          />
          <SetupField
            label={t('gearPages.setups.chainLengthLinks')}
            {...field('drivetrain', 'chain_length')}
            placeholder="116"
          />
        </div>
      </SetupSection>

      <div>
        <label className="block text-xs text-neutral-500 mb-1">{t('gearPages.form.notes')}</label>
        <input
          type="text"
          value={notes}
          onChange={e => setNotes(e.target.value)}
          placeholder={t('gearPages.setups.placeholders.notes')}
          className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
        />
      </div>

      <label className="flex items-center gap-2 cursor-pointer">
        <input
          type="checkbox"
          checked={isActive}
          onChange={e => setIsActive(e.target.checked)}
          className="w-3.5 h-3.5 rounded border-neutral-300 dark:border-neutral-600 text-accent-DEFAULT focus:ring-accent-DEFAULT"
        />
        <span className="text-sm text-neutral-700 dark:text-neutral-300">{t('gearPages.setups.setActive')}</span>
      </label>

      <label className="flex items-start gap-2 cursor-pointer">
        <input
          type="checkbox"
          checked={captureComponents}
          onChange={e => setCaptureComponents(e.target.checked)}
          className="mt-0.5 w-3.5 h-3.5 rounded border-neutral-300 dark:border-neutral-600 text-accent-DEFAULT focus:ring-accent-DEFAULT"
        />
        <span className="text-sm text-neutral-700 dark:text-neutral-300">
          {t('gearPages.setups.captureComponents')}
          <span className="block text-xs text-neutral-500 dark:text-neutral-400">
            {t('gearPages.setups.captureComponentsHelp')}
          </span>
        </span>
      </label>

      <div className="flex gap-2 justify-end">
        <button
          type="button"
          onClick={onCancel}
          className="px-3 py-1.5 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
        >
          {t('gearPages.actions.cancel')}
        </button>
        <button
          type="submit"
          disabled={isSaving || !name.trim()}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {isSaving ? t('gearPages.actions.saving') : t('gearPages.actions.save')}
        </button>
      </div>
    </form>
  )
}

const fieldClass =
  'w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100'

/** What sets the spring: its pressure, or the rate and preload of a coil. */
function SpringFields({
  fields,
  update,
  pressurePlaceholder,
}: {
  fields: SuspensionFields
  update: (changes: Partial<SuspensionFields>) => void
  pressurePlaceholder: string
}) {
  const { t, i18n } = useTranslation()
  const id = useId()
  const number = (text: string) => {
    const value = parseSignedDecimal(text)
    return Number.isNaN(value) ? null : value
  }
  const text = (value: number | null) => (value === null ? '' : technicalNumber(value, i18n.language, false))
  if (fields.spring_type !== 'coil')
    return (
      <SetupField
        label={t('gearPages.setups.pressurePsi')}
        value={fields.pressure_psi}
        onChange={pressure_psi => update({ pressure_psi })}
        placeholder={pressurePlaceholder}
      />
    )
  return (
    <>
      <div>
        <label htmlFor={id} className="block text-xs text-neutral-500 mb-1">
          {t('gearPages.setups.springRate')}
        </label>
        <UnitNumberInput
          id={id}
          value={{ value: number(fields.spring_rate), unit: fields.spring_rate_unit || springRateUnits[0] }}
          allowedUnits={springRateUnits}
          onChange={rate => update({ spring_rate: text(rate.value), spring_rate_unit: rate.unit })}
        />
      </div>
      <div>
        <label htmlFor={`${id}-preload`} className="block text-xs text-neutral-500 mb-1">
          {t('gearPages.setups.preloadTurns')}
        </label>
        <DecimalInput
          id={`${id}-preload`}
          value={number(fields.preload_turns)}
          onChange={turns => update({ preload_turns: text(turns) })}
          className={fieldClass}
        />
      </div>
    </>
  )
}

interface SetupSectionProps {
  label: string
  defaultOpen?: boolean
  children: React.ReactNode
}

function SetupSection({ label, defaultOpen = false, children }: SetupSectionProps) {
  const [open, setOpen] = useState(defaultOpen)
  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-lg">
      <button
        type="button"
        onClick={() => setOpen(!open)}
        className="w-full flex items-center justify-between px-3 py-2 text-sm font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 cursor-pointer"
      >
        {label}
        <svg
          className={`w-4 h-4 text-neutral-400 transition-transform ${open ? '' : '-rotate-90'}`}
          viewBox="0 0 20 20"
          fill="currentColor"
        >
          <path
            fillRule="evenodd"
            d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
            clipRule="evenodd"
          />
        </svg>
      </button>
      {open && <div className="px-3 pb-3 space-y-2">{children}</div>}
    </div>
  )
}

function SetupField({
  label,
  value,
  onChange,
  placeholder,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  placeholder?: string
}) {
  return (
    <label className="block">
      <span className="block text-xs text-neutral-500 mb-1">{label}</span>
      <input
        type="text"
        value={value}
        onChange={e => onChange(e.target.value)}
        placeholder={placeholder}
        className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
      />
    </label>
  )
}

function SelectField({
  label,
  value,
  onChange,
  options,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  options: Array<{ value: string; label: string }>
}) {
  return (
    <label className="block">
      <span className="block text-xs text-neutral-500 mb-1">{label}</span>
      <select
        value={value}
        onChange={e => onChange(e.target.value)}
        className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
      >
        {options.map(option => (
          <option key={option.value} value={option.value}>
            {option.label}
          </option>
        ))}
      </select>
    </label>
  )
}
