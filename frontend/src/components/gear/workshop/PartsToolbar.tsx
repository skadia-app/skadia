import { useId, useState } from 'react'
import { createPortal } from 'react-dom'
import { Columns2, ListTree, Plus, Search, SlidersHorizontal, Table2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import type { WorkshopMetric, WorkshopMount } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearSchemaLabel } from '@/lib/gearSchemaHelpers'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { cn } from '@/lib/utils'
import { ModalShell } from '@/components/ui/ModalShell'
import { title } from './catalog/model'
import { partPositionLabel } from './partPresentation'
import { comparePartGroups, partGroup, partGroupNamer, partUsages, type PartUsage } from './partGroups'
import { freePlaces, partPlace, placeChips, placeLabels, type PartPlace } from './partPlace'
import type { PartMaintenanceFilter } from './partTree'
import { mountFilters, partLayouts, type PartLayout } from './partListPreferences'
import { unplacedChoice, type PartFilters, type PartListData, type PurchaseCondition } from './usePartList'
import { secondaryClass, inlineLinkClass, partSegment, partSegmentItem, primaryClass } from './controls'
import { ScrollFade } from './ScrollFade'

const layoutIcons = { groups: ListTree, table: Table2, split: Columns2 }
const maintenanceFilters: PartMaintenanceFilter[] = ['all', 'due', 'warning', 'measurement', 'unknown', 'none']
const purchaseConditions: PurchaseCondition[] = ['new', 'used']

interface ToolbarProps {
  data: PartListData
  filters: PartFilters
  schema: EffectiveGearSchema
  gear: boolean
  compact: boolean
  layout: PartLayout
  onLayoutChange: (layout: PartLayout) => void
  onMountChange: (mount: WorkshopMount) => void
  metrics: readonly WorkshopMetric[]
  onToggleMetric: (metric: WorkshopMetric) => void
  onAdd?: () => void
  initialPanelOpen: boolean
}

interface FilterChoice {
  label: string
  value: string
  onChange: (value: string) => void
  /** Options of the same group stand next to each other. */
  options: readonly { value: string; label: string; group?: string }[]
}

function FilterSelect({ label, value, onChange, options }: FilterChoice) {
  const entries = (group?: string) =>
    options
      .filter(option => option.group === group)
      .map(option => (
        <option key={option.value} value={option.value}>
          {option.label}
        </option>
      ))
  return (
    <select
      aria-label={label}
      className={`${secondaryClass} max-w-full bg-white dark:bg-neutral-950`}
      value={value}
      onChange={event => onChange(event.target.value)}
    >
      {[...new Set(options.map(option => option.group))].map(group =>
        group === undefined ? (
          entries()
        ) : (
          <optgroup key={group} label={group}>
            {entries(group)}
          </optgroup>
        ),
      )}
    </select>
  )
}

function groupOptions(data: PartListData, typeGroup: string, t: TFunction, locale: string) {
  const language = supportedLanguageFrom(locale)
  const { types, typeGroups } = data
  const fallback = t('workshop.parts.otherGroup')
  const options = [...new Set([...(typeGroups ?? []), ...(typeGroup ? [typeGroup] : [])])]
    .map(key => {
      const type = types.get(key)
      return { key, label: type ? gearSchemaLabel(type, language) : fallback, group: partGroup(types, key) }
    })
    .sort((a, b) => comparePartGroups(a.group, b.group) || a.label.localeCompare(b.label, locale))
  const groupName = partGroupNamer(
    options.map(option => option.group),
    { t, language, fallback },
  )
  return options.map(({ key, label, group }) => ({ value: key, label, group: groupName(group) }))
}

function positionOptions(data: PartListData, schema: EffectiveGearSchema, t: TFunction, locale: string) {
  const language = supportedLanguageFrom(locale)
  const { positions, template } = data
  // A position of an assembly may share its name with one of the equipment; name it with the layout it belongs to.
  const labels = new Map(positions.map(item => [item, partPositionLabel(item, template, language, schema)]))
  return positions.map(item => {
    const label = labels.get(item) ?? item
    const shared = positions.some(other => other !== item && labels.get(other) === label)
    const layout =
      !template?.slots.some(slot => slot.key === item) &&
      schema.templates?.find(entry => entry.slots?.some(slot => slot.key === item))
    const name = shared && layout ? title(layout, language) : ''
    return {
      value: item,
      label: name ? t('workshop.parts.positionInLayout', { position: label, layout: name }) : label,
    }
  })
}

/** Both the inline panel and phone sheet render the same set of choices and write the same filter state. */
function filterChoices({ data, filters, schema, gear, onMountChange }: ToolbarProps, t: TFunction, locale: string) {
  const { typeGroup, position, unplaced, usage, condition, place, filter } = filters
  const freePlace = freePlaces.find(value => value === place)
  const groups = groupOptions(data, typeGroup, t, locale)
  const mounts: WorkshopMount[] =
    !gear && !position ? ['all', ...mountFilters.filter(mount => mount !== 'former')] : mountFilters
  const mount: FilterChoice | false = !place && {
    label: t('workshop.parts.filterMount'),
    value: data.effectiveMount,
    onChange: value => onMountChange(value as WorkshopMount),
    options: mounts.map(value => ({ value, label: t(`workshop.parts.mount.${value}`) })),
  }
  const choices: (FilterChoice | false)[] = [
    (groups.length > 1 || !!typeGroup) && {
      label: t('workshop.parts.filterGroup'),
      value: typeGroup,
      onChange: filters.setTypeGroup,
      options: [{ value: '', label: t('workshop.parts.allGroups') }, ...groups],
    },
    (!!data.positions.length || data.offerUnplaced) && {
      label: t('workshop.parts.filterPosition'),
      value: unplaced ? unplacedChoice : position,
      onChange: filters.setPositionChoice,
      options: [
        { value: '', label: t('workshop.parts.allPositions') },
        ...(data.offerUnplaced ? [{ value: unplacedChoice, label: t('workshop.parts.withoutPosition') }] : []),
        ...positionOptions(data, schema, t, locale),
      ],
    },
    {
      label: t('workshop.partUsage.label'),
      value: usage,
      onChange: value => filters.setUsage(value as PartUsage | ''),
      options: [
        { value: '', label: t('workshop.partUsage.any') },
        ...partUsages.map(value => ({ value, label: t(`workshop.partUsage.${value}`) })),
      ],
    },
    {
      label: t('workshop.parts.condition.label'),
      value: condition,
      onChange: value => filters.setCondition(value as PurchaseCondition | ''),
      options: [
        { value: '', label: t('workshop.parts.condition.all') },
        ...purchaseConditions.map(value => ({ value, label: t(`workshop.parts.condition.${value}`) })),
      ],
    },
    !!place && {
      label: t('workshop.parts.places.free'),
      value: freePlace ?? '',
      onChange: value => filters.setPlace(value ? partPlace(value) : 'available'),
      options: [
        { value: '', label: t('workshop.parts.places.freeAll') },
        ...freePlaces.map(value => ({ value, label: t(placeLabels[value]) })),
      ],
    },
    !!data.maintenance && {
      label: t('workshop.parts.filterMaintenance'),
      value: filter,
      onChange: value => filters.setFilter(value as PartMaintenanceFilter),
      options: maintenanceFilters.map(value => ({ value, label: t(`workshop.parts.maintenanceFilter.${value}`) })),
    },
  ]
  const active = [typeGroup, usage, condition, freePlace, position, unplaced, filter !== 'all'].filter(Boolean).length
  return { choices, mount, freePlace, active }
}

function FilterFields({ choices }: { choices: readonly (FilterChoice | false)[] }) {
  return choices.map(
    choice =>
      choice && (
        <div key={choice.label} className="grid gap-1 text-sm">
          <span className="font-medium">{choice.label}</span>
          <FilterSelect {...choice} />
        </div>
      ),
  )
}

function LayoutSwitch({
  compact,
  layout,
  onLayoutChange,
}: Pick<ToolbarProps, 'compact' | 'layout' | 'onLayoutChange'>) {
  const { t } = useTranslation()
  // Phones only switch between the list and the table; a part opens full screen there anyway.
  const choices = partLayouts.filter(id => !compact || id !== 'split')
  return (
    <div className={cn(partSegment, 'ms-auto')} role="group" aria-label={t('workshop.parts.layoutTitle')}>
      {choices.map(id => {
        const Icon = layoutIcons[id]
        return (
          <button
            type="button"
            key={id}
            className={partSegmentItem(layout === id)}
            aria-pressed={layout === id}
            aria-label={compact ? t(`workshop.parts.layout.${id}`) : undefined}
            onClick={() => onLayoutChange(id)}
          >
            <Icon className="size-4" aria-hidden="true" />
            {!compact && t(`workshop.parts.layout.${id}`)}
          </button>
        )
      })}
    </div>
  )
}

function MetricChoices({ metrics, onToggleMetric }: Pick<ToolbarProps, 'metrics' | 'onToggleMetric'>) {
  const { t } = useTranslation()
  return (
    <fieldset className="flex flex-wrap gap-x-3 gap-y-2 rounded-lg border border-neutral-200 px-3 py-2 text-sm dark:border-neutral-800">
      <legend className="px-1 font-medium">{t('workshop.parts.columns')}</legend>
      {readingMetrics.map(metric => (
        <label key={metric} className="inline-flex cursor-pointer items-center gap-1.5">
          <input
            type="checkbox"
            className="accent-accent-DEFAULT"
            checked={metrics.includes(metric)}
            onChange={() => onToggleMetric(metric)}
          />
          {t(usageMetricLabels[metric])}
        </label>
      ))}
    </fieldset>
  )
}

export function AddPartButton({ onAdd, compact = false }: { onAdd?: () => void; compact?: boolean }) {
  const { t } = useTranslation()
  if (!onAdd) return null
  return (
    <button
      type="button"
      className={
        compact
          ? 'inline-flex shrink-0 cursor-pointer items-center justify-center rounded-lg bg-accent-DEFAULT p-2 text-white transition-colors hover:bg-accent-600 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT'
          : `${primaryClass} shrink-0 whitespace-nowrap`
      }
      aria-label={compact ? t('workshop.parts.actions.create') : undefined}
      onClick={onAdd}
    >
      <Plus className="size-4" aria-hidden="true" />
      {!compact && t('workshop.parts.actions.create')}
    </button>
  )
}

function PlaceChoice({ data, filters, freePlace }: Pick<ToolbarProps, 'data' | 'filters'> & { freePlace?: PartPlace }) {
  const { t } = useTranslation()
  const { place, setPlace } = filters
  if (!place) return null
  const chips: PartPlace[] = [
    // Parts with an unclear mounting get their own choice, but only while there are any.
    ...placeChips.filter(value => value !== 'unknown' || place === value || !!data.statusCounts?.unknown),
    ...(freePlace ? [freePlace] : []),
  ]
  return (
    <ScrollFade className="min-w-0 max-w-full">
      <div className={cn(partSegment, 'w-max max-w-none')} role="group" aria-label={t('workshop.parts.filterStatus')}>
        {chips.map(value => {
          const label = t(placeLabels[value])
          const count = data.statusCounts?.[value]
          return (
            <button
              type="button"
              key={value}
              className={partSegmentItem(place === value)}
              aria-pressed={place === value}
              onClick={() => setPlace(value)}
            >
              {count === undefined ? label : t('workshop.parts.statusChip', { label, count })}
            </button>
          )
        })}
      </div>
    </ScrollFade>
  )
}

function PartsFilterControls(props: ToolbarProps) {
  const { t, i18n } = useTranslation()
  const { compact, data, filters, onAdd, initialPanelOpen } = props
  const [filtersOpen, setFiltersOpen] = useState(false)
  const [panelOpen, setPanelOpen] = useState(initialPanelOpen)
  const filtersId = useId()
  const { choices, mount, active, freePlace } = filterChoices(props, t, i18n.language)
  if (data.bare) return null
  const filterLabel = active ? t('workshop.parts.filtersActive', { count: active }) : t('workshop.parts.filters')
  const metrics = <MetricChoices metrics={props.metrics} onToggleMetric={props.onToggleMetric} />
  const addButton = <AddPartButton onAdd={onAdd} />
  const placeChoice = <PlaceChoice data={data} filters={filters} freePlace={freePlace} />

  return (
    <>
      <div className={cn('flex min-w-0 items-center gap-2', !compact && 'flex-wrap')}>
        <label className={cn('relative min-w-0', compact ? 'flex-1' : 'w-full sm:w-56')}>
          <Search
            className="pointer-events-none absolute start-2 top-1/2 size-4 -translate-y-1/2 text-neutral-500"
            aria-hidden="true"
          />
          <input
            type="search"
            value={filters.search}
            onChange={event => filters.setSearch(event.target.value)}
            aria-label={t('workshop.parts.search')}
            placeholder={t('workshop.parts.searchPlaceholder')}
            className={`${secondaryClass} w-full min-w-0 cursor-text ps-8`}
          />
        </label>
        {!compact && mount && <FilterSelect {...mount} />}
        <button
          type="button"
          className={cn(
            secondaryClass,
            compact ? 'shrink-0' : active > 0 && 'border-accent-DEFAULT dark:border-accent-DEFAULT',
          )}
          aria-haspopup={compact ? 'dialog' : undefined}
          aria-expanded={compact ? undefined : panelOpen}
          aria-controls={compact ? undefined : filtersId}
          onClick={() => (compact ? setFiltersOpen(true) : setPanelOpen(value => !value))}
        >
          <SlidersHorizontal className="size-4" aria-hidden="true" />
          {filterLabel}
        </button>
        {!compact && active > 0 && (
          <button type="button" className={`px-1 py-1.5 text-sm ${inlineLinkClass}`} onClick={filters.clear}>
            {t('workshop.parts.clearFilters')}
          </button>
        )}
        {compact ? <AddPartButton compact onAdd={onAdd} /> : <LayoutSwitch {...props} />}
        {!compact && !filters.place && addButton}
      </div>
      {compact
        ? placeChoice
        : filters.place && (
            <div className="flex flex-wrap items-center justify-between gap-2">
              {placeChoice}
              {addButton}
            </div>
          )}
      {compact
        ? filtersOpen &&
          createPortal(
            <ModalShell
              onClose={() => setFiltersOpen(false)}
              ariaLabel={t('workshop.parts.filters')}
              maxWidth="max-w-none"
              className="mt-auto max-h-[85dvh] w-full self-end overflow-y-auto rounded-b-none p-4"
            >
              <div className="space-y-4">
                <div className="flex items-center justify-between gap-2">
                  <h2 className="text-base font-semibold">{t('workshop.parts.filters')}</h2>
                  <button
                    type="button"
                    aria-label={t('common.close')}
                    className="inline-flex size-9 shrink-0 cursor-pointer items-center justify-center rounded-lg text-neutral-600 hover:bg-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:text-neutral-300 dark:hover:bg-neutral-800"
                    onClick={() => setFiltersOpen(false)}
                  >
                    <X aria-hidden className="size-5" />
                  </button>
                </div>
                <div className="grid gap-3 [&_select]:w-full">
                  <FilterFields choices={[mount, ...choices]} />
                </div>
                {metrics}
                <div className="flex flex-wrap justify-end gap-2">
                  {active > 0 && (
                    <button type="button" className={`${secondaryClass} me-auto`} onClick={filters.clear}>
                      {t('workshop.parts.clearFilters')}
                    </button>
                  )}
                  <button type="button" className={primaryClass} onClick={() => setFiltersOpen(false)}>
                    {t('workshop.parts.showResults')}
                  </button>
                </div>
              </div>
            </ModalShell>,
            document.body,
          )
        : panelOpen && (
            <div
              id={filtersId}
              className="space-y-3 rounded-xl border border-neutral-200 bg-neutral-50 p-3 dark:border-neutral-800 dark:bg-neutral-900/60"
            >
              <div className="grid grid-cols-[repeat(auto-fill,minmax(12rem,1fr))] gap-3 [&_select]:w-full">
                <FilterFields choices={choices} />
              </div>
              {metrics}
            </div>
          )}
    </>
  )
}

export function PartsToolbar(props: ToolbarProps) {
  const { t } = useTranslation()
  const { count, inAssemblies, bare } = props.data
  const { compact } = props
  return (
    <>
      <PartsFilterControls {...props} />
      <div className={cn('flex min-w-0 items-center gap-2', !compact && 'empty:hidden')}>
        {(!!count || inAssemblies > 0) && (
          <div className="flex min-w-0 flex-wrap gap-x-2 text-xs text-neutral-500 dark:text-neutral-400">
            {!!count && <p role="status">{t('workshop.parts.matches', { count })}</p>}
            {inAssemblies > 0 && <p>{t('workshop.parts.inStoredAssemblies', { count: inAssemblies })}</p>}
          </div>
        )}
        {compact && !bare && <LayoutSwitch {...props} />}
      </div>
    </>
  )
}
