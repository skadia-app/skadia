import { DictationTextarea } from '@/components/dictation/DictationTextarea'
import { useId, useState, useRef } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchTags } from '@/api/tags'
import { isSelectableSportTuple, routeSportOptions, sportLabel } from '@/lib/sportTaxonomy'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { Tag } from '@/api/tags'

// ─── Types ────────────────────────────────────────────────────────────────────

export interface RouteSportValue {
  sport_type: string
  sub_type: string
}

export interface RouteMetadataValues extends RouteSportValue {
  name: string
  description: string
  is_electric: boolean
  difficulty: string
  tag_ids: string[]
}

interface Props {
  values: RouteMetadataValues
  onChange: (values: RouteMetadataValues) => void
}

// ─── TagMultiSelect ───────────────────────────────────────────────────────────

function TagMultiSelect({ selected, onChange }: { selected: string[]; onChange: (ids: string[]) => void }) {
  const { t } = useTranslation()
  const [search, setSearch] = useState('')
  const [open, setOpen] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)

  const { data: allTags = [], isPending } = useQuery<Tag[]>({
    queryKey: ['tags'],
    queryFn: fetchTags,
  })

  const selectedSet = new Set(selected)
  const filtered = allTags.filter(t => !t.is_system && t.name.toLowerCase().includes(search.toLowerCase().trim()))

  function toggle(id: string) {
    if (selectedSet.has(id)) {
      onChange(selected.filter(s => s !== id))
    } else {
      onChange([...selected, id])
    }
  }

  // Keep the submitted selection intact when a tag disappears in another tab.
  const byId = new Map(allTags.map(tag => [tag.id, tag]))
  const selectedTags = Array.from(selectedSet, id => {
    const tag = byId.get(id)
    return { id, name: tag?.name ?? t('activityOperations.filters.unknownTag'), color: tag?.color }
  })

  return (
    <div>
      {/* Selected chips */}
      {!isPending && selectedTags.length > 0 && (
        <div className="flex flex-wrap gap-1.5 mb-2">
          {selectedTags.map(tag => (
            <span
              key={tag.id}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-xs font-medium"
              style={
                tag.color
                  ? { backgroundColor: tag.color + '22', color: tag.color, border: `1px solid ${tag.color}55` }
                  : undefined
              }
            >
              {tag.name}
              <button
                type="button"
                onClick={() => toggle(tag.id)}
                className="ml-0.5 opacity-60 hover:opacity-100 cursor-pointer"
                aria-label={t('routePlanner.metadata.removeTag', { name: tag.name })}
              >
                &#10005;
              </button>
            </span>
          ))}
        </div>
      )}

      {/* Search input */}
      <div className="relative">
        <input
          ref={inputRef}
          type="text"
          value={search}
          onChange={e => {
            setSearch(e.target.value)
            setOpen(true)
          }}
          onFocus={() => setOpen(true)}
          onBlur={() => setTimeout(() => setOpen(false), 150)}
          placeholder={t('routePlanner.metadata.searchTagPlaceholder')}
          className="w-full border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent placeholder-neutral-400 dark:placeholder-neutral-500"
        />
        {search && (
          <button
            type="button"
            onMouseDown={e => e.preventDefault()}
            onClick={() => setSearch('')}
            className="absolute right-2 top-1/2 -translate-y-1/2 text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer"
          >
            &#10005;
          </button>
        )}
      </div>

      {/* Dropdown */}
      {open && filtered.length > 0 && (
        <div className="mt-1 max-h-36 overflow-y-auto space-y-0.5">
          {filtered.map(tag => (
            <button
              key={tag.id}
              type="button"
              onMouseDown={e => e.preventDefault()}
              onClick={() => {
                toggle(tag.id)
                setSearch('')
              }}
              className={`w-full flex items-center gap-2 px-2.5 py-1.5 text-sm rounded-md transition-colors text-left cursor-pointer ${
                selectedSet.has(tag.id)
                  ? 'bg-accent-100 dark:bg-accent-DEFAULT/15 text-neutral-900 dark:text-neutral-100'
                  : 'hover:bg-neutral-50 dark:hover:bg-neutral-800 text-neutral-800 dark:text-neutral-200'
              }`}
            >
              <span className="w-2.5 h-2.5 rounded-full flex-shrink-0" style={{ backgroundColor: tag.color }} />
              <span>{tag.name}</span>
              {selectedSet.has(tag.id) && <span className="ml-auto text-xs">&#10003;</span>}
            </button>
          ))}
        </div>
      )}

      {open && search.trim() !== '' && filtered.length === 0 && (
        <div className="mt-1 px-3 py-2 text-sm text-neutral-400 dark:text-neutral-500">
          {t('routePlanner.metadata.noTagsFound')}
        </div>
      )}
    </div>
  )
}

const inputClass =
  'w-full border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent'

const labelClass = 'block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1'

interface FieldProps<T> {
  value: T
  onChange: (value: T) => void
  label?: string
  disabled?: boolean
}

export function RouteNameField({
  value,
  onChange,
  label,
  disabled,
  autoFocus = false,
}: FieldProps<string> & { autoFocus?: boolean }) {
  const { t } = useTranslation()
  const id = useId()
  return (
    <div>
      <label htmlFor={id} className={labelClass}>
        {label ?? t('routePlanner.metadata.name')} <span className="text-red-500">*</span>
      </label>
      <input
        id={id}
        type="text"
        disabled={disabled}
        value={value}
        onChange={e => onChange(e.target.value)}
        required
        autoFocus={autoFocus}
        placeholder={t('routePlanner.metadata.namePlaceholder')}
        className={inputClass}
      />
    </div>
  )
}

export function RouteSportField({ value: values, onChange, label, disabled }: FieldProps<RouteSportValue>) {
  const id = useId()
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const sportOptions = routeSportOptions(language)
  const isOffered = sportOptions.some(
    option => option.sportType === values.sport_type && (option.subType ?? '') === values.sub_type,
  )
  return (
    <div>
      <label htmlFor={id} className={labelClass}>
        {label ?? t('routePlanner.metadata.sport')}
      </label>
      <select
        id={id}
        disabled={disabled}
        value={`${values.sport_type}:${values.sub_type}`}
        onChange={e => {
          const [sport_type, sub_type = ''] = e.target.value.split(':')
          onChange({ sport_type, sub_type })
        }}
        className={inputClass}
      >
        {!isOffered && (
          <option value={`${values.sport_type}:${values.sub_type}`}>
            {isSelectableSportTuple(values.sport_type, values.sub_type)
              ? sportLabel(values.sport_type, values.sub_type, { language })
              : t('routesPage.openSport.choose')}
          </option>
        )}
        {sportOptions.map(({ sportType, subType, label }) => (
          <option key={`${sportType}:${subType ?? ''}`} value={`${sportType}:${subType ?? ''}`}>
            {label}
          </option>
        ))}
      </select>
    </div>
  )
}

export function RouteElectricField({ value, onChange, label, disabled }: FieldProps<boolean>) {
  const { t } = useTranslation()
  return (
    <label className="flex items-center justify-between gap-3 cursor-pointer select-none rounded-md border border-neutral-200 dark:border-neutral-800 px-3 py-2">
      <span className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
        {label ?? t('routePlanner.metadata.eDrive')}
      </span>
      <div className="relative flex-shrink-0">
        <input
          type="checkbox"
          checked={value}
          disabled={disabled}
          onChange={e => onChange(e.target.checked)}
          className="sr-only peer"
        />
        <div className="w-9 h-5 rounded-full bg-neutral-300 dark:bg-neutral-700 peer-checked:bg-accent-DEFAULT transition-colors" />
        <div className="absolute top-0.5 left-0.5 w-4 h-4 rounded-full bg-white shadow transition-transform peer-checked:translate-x-4" />
      </div>
    </label>
  )
}

// ─── RouteMetadataForm ────────────────────────────────────────────────────────

export default function RouteMetadataForm({ values, onChange }: Props) {
  const { t } = useTranslation()
  const update = (patch: Partial<RouteMetadataValues>) => onChange({ ...values, ...patch })

  return (
    <div className="space-y-4">
      {/* Name (required) */}
      <RouteNameField value={values.name} onChange={name => update({ name })} autoFocus />

      {/* Description */}
      <div>
        <label className={labelClass}>{t('routePlanner.metadata.description')}</label>
        <DictationTextarea
          value={values.description}
          onChange={e => update({ description: e.target.value })}
          rows={3}
          placeholder={t('routePlanner.metadata.descriptionPlaceholder')}
          className={`${inputClass} resize-none`}
        />
      </div>

      {/* Sport type + Difficulty side by side */}
      <div className="grid grid-cols-2 gap-4">
        <RouteSportField value={values} onChange={update} />

        <div>
          <label className={labelClass}>{t('routePlanner.metadata.difficulty')}</label>
          <input
            type="text"
            value={values.difficulty}
            onChange={e => update({ difficulty: e.target.value })}
            placeholder={t('routePlanner.metadata.difficultyPlaceholder')}
            className={inputClass}
          />
        </div>
      </div>

      <RouteElectricField value={values.is_electric} onChange={is_electric => update({ is_electric })} />

      {/* Tags multi-select */}
      <div>
        <label className={labelClass}>{t('routePlanner.metadata.tags')}</label>
        <TagMultiSelect selected={values.tag_ids} onChange={tag_ids => update({ tag_ids })} />
      </div>
    </div>
  )
}
