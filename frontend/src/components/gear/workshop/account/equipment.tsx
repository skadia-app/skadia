import type { ReactNode } from 'react'
import {
  Bike,
  CircleGauge,
  Footprints,
  Mountain,
  Package,
  Shirt,
  Snowflake,
  Waves,
  type LucideIcon,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { WorkshopQuery, WorkshopRow, WorkshopStatus } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { gearTypeScope } from '@/lib/gearSchemaHelpers'
import { isGearCategoryScope, type GearCategoryScope } from '@/lib/gearSchemaTypes'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { activityCountLabel, usageText } from '../activityLabel'
import { linkClass } from '../controls'
import { careTone } from '../maintenance/careTone'
import { type Attention, countTexts } from '../maintenance/noticeState'
import { purchaseAge } from '../partAge'
import { equipmentMetrics, equipmentTypeLabel, statusLabel } from '../partPresentation'
import { needsTypeCheck } from '../rows'
import { useWorkshopNotice } from '../useWorkshopNotice'
import { typeCheckLocation, type useWorkshopLinks } from '../workshopLinks'

export const equipmentStatuses = ['active', 'stored', 'retired', 'all'] as const
type EquipmentStatusFilter = (typeof equipmentStatuses)[number]
type EquipmentLayout = 'cards' | 'list'

export interface EquipmentFilters {
  category?: GearCategoryScope
  status: EquipmentStatusFilter
  search: string
  layout: EquipmentLayout
}

/** Filters of the equipment list. They live in the address so both layouts and reloads keep them. */
export function readEquipmentFilters(search: URLSearchParams): EquipmentFilters {
  const type = search.get('type')
  const status = equipmentStatuses.find(value => value === search.get('status')) ?? 'active'
  return {
    category: isGearCategoryScope(type) ? type : undefined,
    status,
    search: search.get('search') ?? '',
    layout: search.get('layout') === 'list' ? 'list' : 'cards',
  }
}

/** The request for the equipment list; the server filters and counts before it pages. */
export function equipmentQuery(filters: EquipmentFilters): WorkshopQuery {
  return {
    view: 'inventory',
    kind: 'gear',
    section: 'items',
    category: filters.category,
    status: filters.status === 'all' ? undefined : (filters.status satisfies WorkshopStatus),
    search: filters.search.trim() || undefined,
  }
}

export const scopeIcons: Record<GearCategoryScope, LucideIcon> = {
  bike: Bike,
  shoes: Footprints,
  winter: Snowflake,
  water: Waves,
  diving: CircleGauge,
  climb: Mountain,
  apparel: Shirt,
  other: Package,
}

export interface EquipmentViewProps {
  rows: readonly WorkshopRow[]
  links: Pick<ReturnType<typeof useWorkshopLinks>, 'url' | 'openNotice' | 'openAll'>
  /** Optional picture for a row, e.g. its photo; the type pictogram is shown otherwise. */
  renderImage?: (row: WorkshopRow, size: 'large' | 'small') => ReactNode
  /** A detail per equipment id that sets apart equipment sharing a name. */
  nameDetails?: ReadonlyMap<string, string>
  /** The workshop zone; it decides the day ages are counted to. */
  zone?: string
}

/** Equipment with due or overdue maintenance first, then due soon, each in the order the server gave. */
export function byAttention<T extends Pick<WorkshopRow, 'notices'>>(rows: readonly T[]): T[] {
  const rank = (row: T) => {
    const page = row.notices
    if (!page?.counts.open) return 2
    return page.counts.due ? 0 : 1
  }
  return rows
    .map((row, index) => ({ row, index, rank: rank(row) }))
    .sort((a, b) => a.rank - b.rank || a.index - b.index)
    .map(item => item.row)
}

/** Labels and values that cards and list show for one piece of equipment. */
export function useEquipmentFacts(row: WorkshopRow, zone = 'UTC') {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const units = useUnitFormatters()
  const language = supportedLanguageFrom(i18n.language)
  const scope = gearTypeScope(schema, row.typeKey, row.scope)
  // The activity count has its own label ("6 runs"), so it is not repeated as a bare number.
  const readings = equipmentMetrics(schema, row.typeKey, row.scope).filter(metric => metric !== 'activity_count')
  const metrics = readings.slice(0, readings[0] === 'use_days' ? 3 : 2)
  const state = row.today.state
  return {
    scope,
    Icon: scopeIcons[scope],
    type: equipmentTypeLabel(schema, row, language),
    metrics,
    /** One text per metric. */
    usage: metrics.map(metric => usageText(t, metric, row.totals, units)),
    activities: activityCountLabel(t, row.totals, scope),
    lifecycle: state === 'active' ? undefined : t(statusLabel(state)),
    // Only things that age by time carry an age, such as a bottle of sealant.
    bought: purchaseAge(row.age, zone, t),
  }
}

/** The maintenance state of one piece of equipment as short chips: what is due stays apart from what is unclear. */
export function EquipmentCareChips({ row, className = '' }: { row: WorkshopRow; className?: string }) {
  const { t } = useTranslation()
  const counts = row.notices?.counts
  // Without a single task nothing is on schedule either.
  if (!counts?.all) return null
  const states = [
    ['due', 'due'],
    ['soon', 'dueSoon'],
    ['clarify', 'unclear'],
  ] as const
  const chips: [Attention, string][] = states
    .filter(([, state]) => counts[state])
    .map(([level, state]) => [level, countTexts({ due: 0, dueSoon: 0, unclear: 0, [state]: counts[state] }, t)[0]])
  if (!chips.length) chips.push(['none', t('workshop.care.states.current')])
  return (
    <span className={`flex flex-wrap gap-1 ${className}`}>
      {chips.map(([level, label]) => (
        <span key={level} className={`rounded-full px-2 py-0.5 text-xs font-medium ${careTone[level].chip}`}>
          {label}
        </span>
      ))}
    </span>
  )
}

/** The photo of the equipment, or a small symbol of its sport beside the name. */
export function EquipmentPicture({
  row,
  Icon,
  renderImage,
  size,
}: Pick<EquipmentViewProps, 'renderImage'> & { row: WorkshopRow; Icon: LucideIcon; size: 'large' | 'small' }) {
  const large = size === 'large'
  return (
    <span
      className={`flex shrink-0 items-center justify-center overflow-hidden rounded-lg bg-accent-DEFAULT/10 text-accent-DEFAULT dark:bg-accent-DEFAULT/15 ${large ? 'size-14' : 'size-8'}`}
    >
      {renderImage?.(row, size) ?? <Icon className={large ? 'size-6' : 'size-4'} aria-hidden="true" />}
    </span>
  )
}

/** Leads from equipment with a wrong or unknown type to its correction. */
export function EquipmentTypeCheck({
  row,
  links,
  className = '',
}: {
  row: WorkshopRow
  links: Pick<EquipmentViewProps['links'], 'url'>
  className?: string
}) {
  const { t } = useTranslation()
  if (!needsTypeCheck(row)) return null
  return (
    <Link to={links.url(undefined, typeCheckLocation)} className={`${linkClass} ${className}`}>
      {t('workshop.home.checkType')}
      <span className="sr-only">: {row.name}</span>
    </Link>
  )
}

/** The first notice of the equipment, chosen by the server like the detail header, and a link to all others; the chips count them. */
export function EquipmentNotice({ row, links }: { row: WorkshopRow; links: EquipmentViewProps['links'] }) {
  const { t } = useTranslation()
  const notice = useWorkshopNotice(row, links)
  if (!notice?.onOpen && !notice?.count) return null
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm">
      <span className="min-w-0 wrap-anywhere">{notice.label}</span>
      {notice.onOpen && (
        <button type="button" className={linkClass} onClick={notice.onOpen}>
          {t('workshop.home.openNotice')}
        </button>
      )}
      {(!notice.onOpen || (notice.count ?? 0) > 1) && (
        <button type="button" className={linkClass} onClick={notice.onShowAll}>
          {t('workshop.detail.overview.allNotices', { count: notice.count })}
        </button>
      )}
    </div>
  )
}
