import { useState, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import {
  FIELD_METADATA,
  type FieldMeta,
  SURFACE_OPTIONS,
  type SurfaceTendency,
  WAY_COST_LIMITS,
  effectiveProfile,
  withProfileValue,
  withoutProfileValues,
  type ProfileConfig,
  type FieldSection,
} from '@/lib/routingProfiles'
import { PROFILE_ORDER } from '@/lib/profileLabels'
import { useRoutingProfileDefaults } from '@/hooks/useRoutingProfileDefaults'
import { Spinner } from '@/components/ui/Spinner'
import { routeSportOptions } from '@/lib/sportTaxonomy'
import { getRouteModifierLabels } from '@/lib/routeModifierLabels'
import type { ModifierFilters, SportPredicate } from '@/lib/sportPredicates'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useSliderValue } from './useSliderValue'
import { fmtNumber } from '@/lib/format'

// ─── Highway cost slider definitions ──────────────────────────────────────

type HighwayCostKey = keyof Pick<
  ProfileConfig,
  | 'path_cost'
  | 'track_cost'
  | 'track_grade1_cost'
  | 'track_grade2_cost'
  | 'track_grade3_cost'
  | 'track_grade4_cost'
  | 'track_grade5_cost'
  | 'footway_cost'
  | 'cycleway_cost'
  | 'bridleway_cost'
  | 'pedestrian_cost'
  | 'residential_cost'
  | 'service_cost'
  | 'unclassified_cost'
  | 'tertiary_cost'
  | 'secondary_cost'
  | 'primary_cost'
>

interface HighwayCostDef {
  key: HighwayCostKey
  group: 'trails' | 'roads'
  hint?: string
}

const HIGHWAY_COST_DEFS: HighwayCostDef[] = [
  // Trails group
  { key: 'path_cost', group: 'trails' },
  { key: 'track_cost', group: 'trails' },
  { key: 'track_grade1_cost', group: 'trails' },
  { key: 'track_grade2_cost', group: 'trails' },
  { key: 'track_grade3_cost', group: 'trails' },
  { key: 'track_grade4_cost', group: 'trails' },
  { key: 'track_grade5_cost', group: 'trails' },
  { key: 'footway_cost', group: 'trails' },
  { key: 'bridleway_cost', group: 'trails' },
  { key: 'pedestrian_cost', group: 'trails' },
  // Roads group
  { key: 'cycleway_cost', group: 'roads' },
  { key: 'residential_cost', group: 'roads' },
  { key: 'service_cost', group: 'roads' },
  { key: 'unclassified_cost', group: 'roads' },
  { key: 'tertiary_cost', group: 'roads' },
  { key: 'secondary_cost', group: 'roads' },
  { key: 'primary_cost', group: 'roads' },
]

const VISIBLE_MODIFIER_FILTER_KEYS = ['is_electric'] as const satisfies readonly (keyof ModifierFilters)[]
function modifierFilterOptions(): { key: keyof ModifierFilters; label: string }[] {
  const labels = getRouteModifierLabels()
  return VISIBLE_MODIFIER_FILTER_KEYS.map(key => ({ key, label: labels[key] }))
}
type ModifierFilterValue = 'any' | 'true' | 'false'

// ─── Sub-components ────────────────────────────────────────────────────────

interface SliderFieldProps {
  label: string
  value: number
  min: number
  max: number
  step: number
  unit?: string
  hint?: string
  onChange: (v: number) => void
  fieldKey: string
  editingField: string | null
  editValue: string
  onStartEdit: (key: string, currentValue: number) => void
  onEditChange: (v: string) => void
  onCommitEdit: (key: string, min: number, max: number) => void
  onCancelEdit: () => void
}

function SliderField({
  label,
  value,
  min,
  max,
  step,
  unit,
  hint,
  onChange,
  fieldKey,
  editingField,
  editValue,
  onStartEdit,
  onEditChange,
  onCommitEdit,
  onCancelEdit,
}: SliderFieldProps) {
  const { t } = useTranslation()
  const slider = useSliderValue(value, onChange)
  const display = step < 1 ? fmtNumber(slider.value, 2) : fmtNumber(Math.round(slider.value), { useGrouping: false })
  const isEditing = editingField === fieldKey
  const isOverMax = slider.value > max

  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between">
        <span className="text-xs text-neutral-700 dark:text-neutral-300">{label}</span>
        {isEditing ? (
          <input
            type="number"
            step="any"
            min={min}
            max={max}
            autoFocus
            value={editValue}
            onChange={e => onEditChange(e.target.value)}
            onFocus={e => e.target.select()}
            onBlur={() => onCommitEdit(fieldKey, min, max)}
            onKeyDown={e => {
              if (e.key === 'Enter') onCommitEdit(fieldKey, min, max)
              else if (e.key === 'Escape') onCancelEdit()
            }}
            className="w-16 text-xs font-mono tabular-nums text-right bg-neutral-100 dark:bg-neutral-800 border border-neutral-300 dark:border-neutral-600 rounded px-1 py-0 focus:outline-none focus:border-[var(--color-accent-DEFAULT,#F97316)]"
          />
        ) : (
          <button
            onClick={() => onStartEdit(fieldKey, value)}
            title={t('routePlanner.profileEditor.editValue')}
            className={`text-xs font-mono tabular-nums cursor-pointer hover:opacity-70 transition-opacity ${
              isOverMax ? 'text-orange-500' : 'text-neutral-500 dark:text-neutral-400'
            }`}
          >
            {display}
            {unit ? ` ${unit}` : ''}
          </button>
        )}
      </div>
      <input
        type="range"
        min={min}
        max={max}
        step={step}
        value={Math.min(slider.value, max)}
        {...slider.handlers}
        className="w-full h-1.5 rounded-full appearance-none cursor-pointer accent-[var(--color-accent-DEFAULT,#F97316)] bg-neutral-200 dark:bg-neutral-700"
      />
      {hint && <p className="text-[10px] text-neutral-400 dark:text-neutral-500 leading-snug">{hint}</p>}
    </div>
  )
}

interface SwitchFieldProps {
  label: string
  value: boolean
  hint?: string
  onChange: (v: boolean) => void
}

function SwitchField({ label, value, hint, onChange }: SwitchFieldProps) {
  return (
    <label className="flex items-start justify-between gap-2 cursor-pointer">
      <span className="flex-1 min-w-0">
        <span className="text-xs text-neutral-700 dark:text-neutral-300">{label}</span>
        {hint && <span className="block text-[10px] text-neutral-400 dark:text-neutral-500 leading-snug">{hint}</span>}
      </span>
      <button
        type="button"
        role="switch"
        aria-label={label}
        aria-checked={value}
        onClick={() => onChange(!value)}
        className={`relative inline-flex h-4 w-8 flex-shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-2 dark:focus-visible:ring-offset-neutral-900 mt-0.5 ${
          value ? 'bg-[var(--color-accent-DEFAULT,#F97316)]' : 'bg-neutral-300 dark:bg-neutral-600'
        }`}
      >
        <span
          className={`pointer-events-none inline-block h-3 w-3 transform rounded-full bg-white shadow ring-0 transition duration-200 ${
            value ? 'translate-x-4' : 'translate-x-0'
          }`}
        />
      </button>
    </label>
  )
}

interface IntSegmentedProps {
  label: string
  value: number
  min: number
  max: number
  hint?: string
  onChange: (v: number) => void
}

function IntSegmented({ label, value, min, max, hint, onChange }: IntSegmentedProps) {
  const { t } = useTranslation()
  const options = Array.from({ length: max - min + 1 }, (_, i) => min + i)

  return (
    <div className="space-y-1">
      <span className="text-xs text-neutral-700 dark:text-neutral-300">{label}</span>
      <div className="flex gap-0.5">
        {options.map(opt => (
          <button
            key={opt}
            onClick={() => onChange(opt)}
            className={`flex-1 text-xs py-0.5 rounded transition-colors cursor-pointer ${
              value === opt
                ? 'bg-[var(--color-accent-DEFAULT,#F97316)] text-white font-medium'
                : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700'
            }`}
          >
            {opt === -1 ? (
              <span title={t('routePlanner.suggestion.mtb.none')} aria-label={t('routePlanner.suggestion.mtb.none')}>
                ∞
              </span>
            ) : (
              opt
            )}
          </button>
        ))}
      </div>
      {hint && <p className="text-[10px] text-neutral-400 dark:text-neutral-500 leading-snug">{hint}</p>}
    </div>
  )
}

// ─── Highway Cost Slider ──────────────────────────────────────────────────

interface HighwayCostSliderProps {
  label: string
  value: number
  defaultValue: number | null
  hint?: string
  isModified: boolean
  onChange: (v: number) => void
  onReset: () => void
  fieldKey: string
  editingField: string | null
  editValue: string
  onStartEdit: (key: string, currentValue: number) => void
  onEditChange: (v: string) => void
  onCommitEdit: (key: string, min: number, max: number) => void
  onCancelEdit: () => void
}

function HighwayCostSlider({
  label,
  value,
  defaultValue,
  hint,
  isModified,
  onChange,
  onReset,
  fieldKey,
  editingField,
  editValue,
  onStartEdit,
  onEditChange,
  onCommitEdit,
  onCancelEdit,
}: HighwayCostSliderProps) {
  const { t } = useTranslation()
  const slider = useSliderValue(value, onChange)
  const blocked = defaultValue === null
  const displayVal = fmtNumber(slider.value, 1)
  const defaultDisplay = defaultValue !== null ? fmtNumber(defaultValue, 1) : t('routePlanner.profileEditor.blocked')
  const isEditing = editingField === fieldKey
  const hwMin = WAY_COST_LIMITS.min
  const hwMax = Math.max(10, defaultValue ?? 0)
  const isOverMax = slider.value > hwMax

  return (
    <div className={`space-y-1 ${blocked ? 'opacity-40' : ''}`}>
      <div className="flex items-center justify-between gap-1">
        <span className="text-xs text-neutral-700 dark:text-neutral-300 flex-1 min-w-0 truncate">{label}</span>
        <div className="flex items-center gap-1.5 flex-shrink-0">
          {isModified && !blocked && (
            <button
              onClick={onReset}
              className="text-[9px] text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer transition-colors"
              title={t('routePlanner.profileEditor.resetToDefaultWithValue', { value: defaultDisplay })}
            >
              <svg className="w-3 h-3" viewBox="0 0 20 20" fill="currentColor">
                <path
                  fillRule="evenodd"
                  d="M15.312 11.424a5.5 5.5 0 01-9.201 2.466l-.312-.311h2.433a.75.75 0 000-1.5H4.28a.75.75 0 00-.75.75v3.955a.75.75 0 001.5 0v-2.146l.312.31a7 7 0 0011.712-3.138.75.75 0 00-1.449-.386zm-10.624-2.85a5.5 5.5 0 019.201-2.466l.312.311h-2.433a.75.75 0 000 1.5h3.952a.75.75 0 00.75-.75V3.214a.75.75 0 00-1.5 0v2.146l-.312-.31A7 7 0 003.244 8.188a.75.75 0 001.449.386z"
                  clipRule="evenodd"
                />
              </svg>
            </button>
          )}
          {blocked ? (
            <span className="text-xs font-mono text-neutral-500 dark:text-neutral-400 tabular-nums w-8 text-right">
              --
            </span>
          ) : isEditing ? (
            <input
              type="number"
              step="any"
              {...WAY_COST_LIMITS}
              autoFocus
              value={editValue}
              onChange={e => onEditChange(e.target.value)}
              onFocus={e => e.target.select()}
              onBlur={() => onCommitEdit(fieldKey, hwMin, WAY_COST_LIMITS.max)}
              onKeyDown={e => {
                if (e.key === 'Enter') onCommitEdit(fieldKey, hwMin, WAY_COST_LIMITS.max)
                else if (e.key === 'Escape') onCancelEdit()
              }}
              className="w-14 text-xs font-mono tabular-nums text-right bg-neutral-100 dark:bg-neutral-800 border border-neutral-300 dark:border-neutral-600 rounded px-1 py-0 focus:outline-none focus:border-[var(--color-accent-DEFAULT,#F97316)]"
            />
          ) : (
            <button
              onClick={() => onStartEdit(fieldKey, value)}
              title={t('routePlanner.profileEditor.editValue')}
              className={`text-xs font-mono tabular-nums w-8 text-right cursor-pointer hover:opacity-70 transition-opacity ${
                isOverMax ? 'text-orange-500' : 'text-neutral-500 dark:text-neutral-400'
              }`}
            >
              {displayVal}
            </button>
          )}
        </div>
      </div>
      <input
        type="range"
        min={hwMin}
        max={hwMax}
        step={0.5}
        value={blocked ? hwMin : Math.min(slider.value, hwMax)}
        disabled={blocked}
        {...slider.handlers}
        title={t('routePlanner.profileEditor.defaultValue', { value: defaultDisplay })}
        className={`w-full h-1.5 rounded-full appearance-none ${
          blocked
            ? 'cursor-not-allowed bg-neutral-200 dark:bg-neutral-700'
            : 'cursor-pointer accent-[var(--color-accent-DEFAULT,#F97316)] bg-neutral-200 dark:bg-neutral-700'
        }`}
      />
      {hint && <p className="text-[10px] text-neutral-400 dark:text-neutral-500 leading-snug">{hint}</p>}
    </div>
  )
}

// ─── Collapsible Section ───────────────────────────────────────────────────

interface SectionProps {
  title: string
  children: React.ReactNode
  onReset: () => void
  defaultOpen?: boolean
}

function Section({ title, children, onReset, defaultOpen = false }: SectionProps) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(defaultOpen)

  return (
    <div className="border-b border-neutral-100 dark:border-neutral-800 last:border-0">
      <div className="flex items-center justify-between px-3 py-2">
        <button onClick={() => setOpen(o => !o)} className="flex items-center gap-1.5 flex-1 text-left cursor-pointer">
          <svg
            className={`w-3 h-3 text-neutral-400 transition-transform flex-shrink-0 ${open ? 'rotate-90' : ''}`}
            viewBox="0 0 20 20"
            fill="currentColor"
          >
            <path
              fillRule="evenodd"
              d="M7.21 14.77a.75.75 0 01.02-1.06L11.168 10 7.23 6.29a.75.75 0 111.04-1.08l4.5 4.25a.75.75 0 010 1.08l-4.5 4.25a.75.75 0 01-1.06-.02z"
              clipRule="evenodd"
            />
          </svg>
          <span className="text-[10px] font-semibold uppercase tracking-wide text-neutral-500 dark:text-neutral-400">
            {title}
          </span>
        </button>
        <button
          onClick={onReset}
          className="text-[10px] text-neutral-400 dark:text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-200 cursor-pointer transition-colors"
          title={t('routePlanner.profileEditor.resetSectionTitle')}
        >
          {t('routePlanner.profileEditor.reset')}
        </button>
      </div>
      {open && <div className="px-3 pb-3 space-y-3">{children}</div>}
    </div>
  )
}

// ─── ProfileEditor ─────────────────────────────────────────────────────────

// Keep unsupported imported options intact, including on section reset.
function sectionFields(section: FieldSection, profile: string) {
  return FIELD_METADATA.filter(field => {
    if (field.section !== section) return false
    if (field.key === 'path_preference') return profile === 'mtb'
    return field.key !== 'max_via_ferrata' || profile === 'hiking'
  })
}

function minimumValue(field: FieldMeta) {
  if (field.key === 'max_mtb_scale' || field.key === 'max_sac_scale') return -1
  return field.min ?? 0
}

export interface ProfileEditorProps {
  config: ProfileConfig
  onChange: (config: ProfileConfig) => void
}

export default function ProfileEditor({ config, onChange }: ProfileEditorProps) {
  const { t, i18n } = useTranslation()
  const currentProfile = config.profile
  const defaultsQuery = useRoutingProfileDefaults(currentProfile)
  // Includes the way costs, with null for blocked types.
  const serverDefaults = defaultsQuery.data
  const values = useMemo(() => effectiveProfile(config, serverDefaults), [config, serverDefaults])

  // Inline editing state
  const [editingField, setEditingField] = useState<string | null>(null)
  const [editValue, setEditValue] = useState('')
  const [initialEditValue, setInitialEditValue] = useState('')

  function handleStartEdit(key: string, currentValue: number) {
    setEditingField(key)
    setEditValue(String(currentValue))
    setInitialEditValue(String(currentValue))
  }

  function handleCommitEdit(key: string, min: number, max: number) {
    const parsed = parseFloat(editValue)
    if (!isNaN(parsed) && editValue !== initialEditValue) {
      updateField(key as keyof ProfileConfig, Math.min(max, Math.max(min, parsed)))
    }
    setEditingField(null)
  }

  function handleCancelEdit() {
    setEditingField(null)
  }

  function updateField<K extends keyof ProfileConfig>(key: K, value: ProfileConfig[K]) {
    onChange(withProfileValue(config, key, value, serverDefaults))
  }

  function resetSection(section: FieldSection) {
    const keys = sectionFields(section, currentProfile).map(f => f.key)
    if (section === 'environment') keys.push('surface_tendency')
    if (keys.includes('max_via_ferrata')) keys.push('allow_unscaled_via_ferrata')
    onChange(withoutProfileValues(config, keys))
  }

  function resetHighwayCosts() {
    onChange(
      withoutProfileValues(
        config,
        HIGHWAY_COST_DEFS.map(def => def.key),
      ),
    )
  }

  function getHighwayHint(def: HighwayCostDef): string | undefined {
    if (def.key === 'track_cost' && currentProfile === 'road') {
      return t('routePlanner.profileEditor.highway.roadTrackHint')
    }
    return def.hint
  }

  // Without the defaults, unchanged values would show up wrong.
  const defaultsNotice = defaultsQuery.isError ? (
    <p className="text-xs text-red-600 dark:text-red-400">
      {t('routePlanner.hook.profileDefaultsLoadFailed')}{' '}
      <button
        type="button"
        onClick={() => void defaultsQuery.refetch()}
        className="text-accent-DEFAULT hover:underline cursor-pointer"
      >
        {t('common.retry')}
      </button>
    </p>
  ) : (
    <div className="flex items-center justify-center gap-2 text-xs text-neutral-400">
      <Spinner className="h-3.5 w-3.5" />
      {t('routePlanner.panel.loadingProfileDefaults')}
    </div>
  )

  const sections = ['elevation', 'difficulty', 'environment', 'paths', 'behavior'] as FieldSection[]
  const predicates = config.predicates ?? []
  const routeSportOptionsForLocale = useMemo(
    () => routeSportOptions(supportedLanguageFrom(i18n.language)),
    [i18n.language],
  )

  function predicateValue(predicate: SportPredicate): string {
    return `${predicate.sport}/${predicate.sub_type ?? ''}`
  }

  function predicateFromValue(value: string): SportPredicate | null {
    if (value === '') return null
    const [sportType, subType = ''] = value.split('/')
    const predicate: SportPredicate = { sport: sportType }
    if (subType !== '') {
      predicate.sub_type = subType
    }
    return predicate
  }

  function updatePredicate(index: number, value: string) {
    const predicate = predicateFromValue(value)
    const next = [...predicates]
    if (predicate === null) {
      next.splice(index, 1)
    } else {
      next[index] = predicate
    }
    onChange({ ...config, predicates: next.length > 0 ? next : undefined, sport_types: undefined })
  }

  function addPredicate() {
    const firstOption = routeSportOptionsForLocale[0]
    if (!firstOption) return
    const predicate: SportPredicate = { sport: firstOption.sportType }
    if (firstOption.subType) predicate.sub_type = firstOption.subType
    onChange({ ...config, predicates: [...predicates, predicate], sport_types: undefined })
  }

  function updateModifierFilter(key: keyof ModifierFilters, value: ModifierFilterValue) {
    const next = { ...(config.modifier_filters ?? {}) }
    if (value === 'any') {
      delete next[key]
    } else {
      next[key] = value === 'true'
    }
    onChange({ ...config, modifier_filters: next })
  }

  function modifierFilterValue(key: keyof ModifierFilters): ModifierFilterValue {
    const value = config.modifier_filters?.[key]
    if (value === undefined) return 'any'
    return value ? 'true' : 'false'
  }

  return (
    <div className="flex flex-col">
      {/* Profile tabs */}
      <div className="px-3 pt-2.5 pb-2 border-b border-neutral-100 dark:border-neutral-800">
        <div className="text-[10px] font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide mb-1.5">
          {t('routePlanner.profileEditor.profile')}
        </div>
        <div className="flex gap-1 flex-wrap">
          {PROFILE_ORDER.map(name => {
            const label = t(`routePlanner.profileEditor.profiles.${name}.label`)
            const description = t(`routePlanner.profileEditor.profiles.${name}.description`)
            return (
              <button
                key={name}
                onClick={() => onChange({ profile: name })}
                title={description}
                className={`px-2 py-1 rounded text-xs font-medium transition-colors cursor-pointer ${
                  currentProfile === name
                    ? 'bg-[var(--color-accent-DEFAULT,#F97316)] text-white'
                    : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700'
                }`}
              >
                {label}
              </button>
            )
          })}
        </div>
      </div>

      <div className="px-3 py-2.5 border-b border-neutral-100 dark:border-neutral-800 space-y-2">
        <div className="text-[10px] font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
          {t('routePlanner.profileEditor.sportMapping')}
        </div>
        <div className="space-y-1.5">
          {predicates.length === 0 && (
            <div className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('routePlanner.profileEditor.notSet')}
            </div>
          )}
          {predicates.map((predicate, idx) => (
            <div key={`${idx}-${predicateValue(predicate)}`} className="flex items-center gap-1.5">
              <select
                value={predicateValue(predicate)}
                onChange={e => updatePredicate(idx, e.target.value)}
                className="min-w-0 flex-1 text-xs rounded-md border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-800 dark:text-neutral-200 px-2 py-1.5 focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
                aria-label={t('routePlanner.profileEditor.sportMappingNumber', { number: idx + 1 })}
              >
                {routeSportOptionsForLocale.map(option => (
                  <option
                    key={`${option.sportType}/${option.subType ?? ''}`}
                    value={`${option.sportType}/${option.subType ?? ''}`}
                  >
                    {option.label}
                  </option>
                ))}
              </select>
              <button
                type="button"
                onClick={() => updatePredicate(idx, '')}
                className="h-7 w-7 rounded-md border border-neutral-200 dark:border-neutral-700 text-neutral-500 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
                aria-label={t('routePlanner.profileEditor.removeSportMapping')}
              >
                ×
              </button>
            </div>
          ))}
          <button
            type="button"
            onClick={addPredicate}
            className="text-xs text-accent-600 dark:text-accent-400 hover:underline cursor-pointer"
          >
            {t('routePlanner.profileEditor.addSportMapping')}
          </button>
        </div>
        <div className="grid grid-cols-2 gap-1.5">
          {modifierFilterOptions().map(option => (
            <label key={option.key} className="space-y-1 text-xs text-neutral-700 dark:text-neutral-300">
              <span>{option.label}</span>
              <select
                value={modifierFilterValue(option.key)}
                onChange={e => updateModifierFilter(option.key, e.target.value as ModifierFilterValue)}
                className="w-full rounded-md border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-xs text-neutral-800 dark:text-neutral-200"
              >
                <option value="any">{t('routePlanner.profileEditor.modifierValue.any')}</option>
                <option value="true">{t('routePlanner.profileEditor.modifierValue.yes')}</option>
                <option value="false">{t('routePlanner.profileEditor.modifierValue.no')}</option>
              </select>
            </label>
          ))}
        </div>
      </div>

      {!serverDefaults && <div className="px-3 py-2">{defaultsNotice}</div>}

      {/* Collapsible sections */}
      {sections.map((section, idx) => {
        const fields = sectionFields(section, currentProfile)
        if (fields.length === 0) return null
        const shownFields = serverDefaults ? fields : []

        return (
          <Section
            key={section}
            title={t(`routePlanner.profileEditor.sections.${section}`)}
            onReset={() => resetSection(section)}
            defaultOpen={idx === 0}
          >
            {section === 'environment' && serverDefaults && (
              <label className="block text-xs text-neutral-700 dark:text-neutral-300">
                {t('routePlanner.suggestion.surfaceLabel')}
                <select
                  className="mt-1 w-full rounded-md border border-neutral-300 bg-white px-2 py-1 dark:border-neutral-700 dark:bg-neutral-900"
                  value={values.surface_tendency ?? 'mixed'}
                  onChange={event => updateField('surface_tendency', event.target.value as SurfaceTendency)}
                >
                  {SURFACE_OPTIONS.map(option => (
                    <option key={option.value} value={option.value}>
                      {t(option.labelKey)}
                    </option>
                  ))}
                </select>
              </label>
            )}
            {shownFields.map(field => {
              if (field.type === 'boolean') {
                return (
                  <SwitchField
                    key={field.key}
                    label={t(`routePlanner.profileEditor.fields.${field.key}.label`)}
                    value={Boolean(values[field.key])}
                    hint={field.hint ? t(`routePlanner.profileEditor.fields.${field.key}.hint`) : undefined}
                    onChange={v => updateField(field.key, v as ProfileConfig[typeof field.key])}
                  />
                )
              }

              const minimum = minimumValue(field)
              const numVal = Number(values[field.key] ?? minimum)

              if (field.type === 'int') {
                if (field.key === 'max_via_ferrata') {
                  const vfVal = Math.round(numVal)
                  return (
                    <div key={field.key} className="space-y-1">
                      <IntSegmented
                        label={t(`routePlanner.profileEditor.fields.${field.key}.label`)}
                        value={vfVal}
                        min={minimum}
                        max={field.max ?? 6}
                        hint={field.hint ? t(`routePlanner.profileEditor.fields.${field.key}.hint`) : undefined}
                        onChange={v => updateField(field.key, v as ProfileConfig[typeof field.key])}
                      />
                      {vfVal > 0 && (
                        <>
                          <p className="text-[10px] text-neutral-400 dark:text-neutral-500 leading-snug">
                            {t('routePlanner.profileEditor.viaFerrataConfirmedOnly', { level: vfVal })}
                          </p>
                          <label className="flex items-start gap-2 py-1 cursor-pointer">
                            <input
                              type="checkbox"
                              checked={values.allow_unscaled_via_ferrata ?? false}
                              onChange={e => updateField('allow_unscaled_via_ferrata', e.target.checked)}
                              className="mt-0.5 h-3.5 w-3.5 flex-shrink-0 accent-[var(--color-accent-DEFAULT,#F97316)] cursor-pointer"
                            />
                            <div>
                              <span className="text-xs text-neutral-700 dark:text-neutral-300">
                                {t('routePlanner.profileEditor.allowUnscaledViaFerrata')}
                              </span>
                              <p className="text-[10px] text-red-600 dark:text-red-400 leading-snug">
                                {t('routePlanner.profileEditor.unscaledViaFerrataWarning')}
                              </p>
                            </div>
                          </label>
                        </>
                      )}
                    </div>
                  )
                }

                return (
                  <IntSegmented
                    key={field.key}
                    label={t(`routePlanner.profileEditor.fields.${field.key}.label`)}
                    value={Math.round(numVal)}
                    min={minimum}
                    max={field.max ?? 10}
                    hint={field.hint ? t(`routePlanner.profileEditor.fields.${field.key}.hint`) : undefined}
                    onChange={v => updateField(field.key, v as ProfileConfig[typeof field.key])}
                  />
                )
              }

              // type === 'number'
              return (
                <SliderField
                  key={field.key}
                  label={t(`routePlanner.profileEditor.fields.${field.key}.label`)}
                  value={numVal}
                  min={minimum}
                  max={field.max ?? 1}
                  step={field.step ?? 0.1}
                  unit={field.unit}
                  hint={field.hint ? t(`routePlanner.profileEditor.fields.${field.key}.hint`) : undefined}
                  onChange={v => updateField(field.key, v as ProfileConfig[typeof field.key])}
                  fieldKey={field.key}
                  editingField={editingField}
                  editValue={editValue}
                  onStartEdit={handleStartEdit}
                  onEditChange={setEditValue}
                  onCommitEdit={handleCommitEdit}
                  onCancelEdit={handleCancelEdit}
                />
              )
            })}
          </Section>
        )
      })}

      {/* Highway cost section */}
      <Section title={t('routePlanner.profileEditor.highway.title')} onReset={resetHighwayCosts} defaultOpen={false}>
        {serverDefaults &&
          (['trails', 'roads'] as const).map(group => {
            const groupDefs = HIGHWAY_COST_DEFS.filter(d => d.group === group)
            return (
              <div key={group} className="space-y-2">
                <div className="text-[10px] font-medium text-neutral-400 dark:text-neutral-500 uppercase tracking-wide">
                  {t(`routePlanner.profileEditor.highway.groups.${group}`)}
                </div>
                {groupDefs.map(def => {
                  const serverDefault = serverDefaults[def.key]
                  const blocked = serverDefault === null
                  const displayValue = values[def.key] ?? 1
                  const isModified = !blocked && displayValue !== serverDefault

                  return (
                    <HighwayCostSlider
                      key={def.key}
                      label={t(`routePlanner.profileEditor.highway.costs.${def.key}`)}
                      value={displayValue}
                      defaultValue={serverDefault}
                      hint={getHighwayHint(def)}
                      isModified={isModified}
                      onChange={v => updateField(def.key, v)}
                      onReset={() => onChange(withoutProfileValues(config, [def.key]))}
                      fieldKey={def.key}
                      editingField={editingField}
                      editValue={editValue}
                      onStartEdit={handleStartEdit}
                      onEditChange={setEditValue}
                      onCommitEdit={handleCommitEdit}
                      onCancelEdit={handleCancelEdit}
                    />
                  )
                })}
              </div>
            )
          })}
      </Section>
    </div>
  )
}
