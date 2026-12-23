import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import {
  Activity,
  Bike,
  CalendarCheck,
  CalendarDays,
  ChevronDown,
  ChevronRight,
  Footprints,
  MoveHorizontal,
  Package,
  Pencil,
  Shirt,
  Snowflake,
  Timer,
  TrendingDown,
  TrendingUp,
  Waves,
  type LucideIcon,
} from 'lucide-react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import type { Gear, GearStatus } from '@/api/types'
import type { WorkshopMetric, WorkshopTotals } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { gearTypeLabel, gearTypeScope } from '@/lib/gearSchemaHelpers'
import { gearCategoryLabel } from '@/lib/gearSchemaTypes'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { activityLabel } from './activityLabel'
import { formatWorkshopTotal } from './format'
import { useDuplicateNameDetails } from './equipmentNames'
import { equipmentMetrics } from './partPresentation'
import type { useWorkshopSelection } from './selection'
import { gearArt } from './gearArt'
import { stickyHeaderOffset } from './stickyOffset'
import { OpeningNote } from './OpeningNote'
import { ReferenceDate, showsReferenceDate, UsagePeriod } from './WorkshopRange'
import { brandModelName } from './identityCodes'
import { linkClass, secondaryClass } from './controls'
import { useDocumentImage } from './useDocumentImage'

export interface WorkshopHeaderProps {
  gear?: Gear
  /** Equipment to switch to; brand, model and dates set apart equipment that shares a name. */
  equipment?: readonly (Pick<Gear, 'id' | 'name'> &
    Partial<Pick<Gear, 'brand' | 'model' | 'purchased_at' | 'created_at'>>)[]
  totals?: WorkshopTotals
  selection: ReturnType<typeof useWorkshopSelection>
  zone?: string
  snapshotAt?: string
  /** Title of the activity the equipment is shown at, when opened from an activity. */
  activityTitle?: string
  inventoryHref: string
  /** Where the scope crumb leads, e.g. the equipment list filtered to the scope. */
  scopeHref?: string
  onEquipmentChange?: (gearId: string) => void
  /** Adds an entry to the equipment picker that starts creating new equipment. */
  onAddEquipment?: () => void
  onEdit?: () => void
  onStatusChange?: (status: GearStatus) => void
  statusPending?: boolean
  /** The photo every list shows for the equipment. */
  photoDocumentId?: string
  /** The equipment has a rear shock, shown in its drawing. */
  suspension?: boolean
  children?: ReactNode
}

const focus = 'focus-visible:outline-2 focus-visible:outline-accent-DEFAULT'

const addEquipmentValue = '__add-equipment__'

// Phones show each metric in one line with its icon; the label stays for screen readers.
const metrics: { metric: WorkshopMetric; label?: string; icon: LucideIcon }[] = [
  { metric: 'distance_m', label: 'gearPages.metrics.distance', icon: MoveHorizontal },
  { metric: 'elevation_gain_m', label: 'gearPages.metrics.elevationGain', icon: TrendingUp },
  { metric: 'elevation_loss_m', label: 'gearPages.metrics.elevationLoss', icon: TrendingDown },
  { metric: 'moving_time_s', label: 'activityStats.movingTime', icon: Timer },
  { metric: 'activity_count', icon: Activity },
  { metric: 'use_days', label: 'workshop.care.metrics.use_days', icon: CalendarCheck },
]

export function WorkshopHeader({
  gear,
  equipment,
  totals,
  selection,
  zone,
  snapshotAt,
  activityTitle,
  inventoryHref,
  scopeHref,
  onEquipmentChange,
  onAddEquipment,
  onEdit,
  onStatusChange,
  statusPending,
  photoDocumentId,
  suspension,
  children,
}: WorkshopHeaderProps) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const scope = gear && gearTypeScope(schema, gear.type, gear.scope)
  const statusLabel = gear && t(`gearPages.status.${gear.status}`)
  const typeLabel = gear && gearTypeLabel(schema, gear.type, language)
  const details = gear && [typeLabel, brandModelName(gear)].filter(Boolean).join(' · ')
  const choices = equipment ?? []
  const nameDetails = useDuplicateNameDetails(choices, choices)
  const leading = gear ? equipmentMetrics(schema, gear.type, gear.scope) : []
  // Equipment that measures no distance starts with its own readings; the others keep the common order.
  const rank = ({ metric }: { metric: WorkshopMetric }) =>
    leading[0] === 'use_days' && leading.includes(metric) ? leading.indexOf(metric) : leading.length
  const shownMetrics = metrics.filter(({ metric }) => totals?.[metric] !== undefined).sort((a, b) => rank(a) - rank(b))
  const mainMetric = shownMetrics[0]?.metric
  // Phones keep the main metric and one more, from 390 px two more, in one compact row.
  const compactMetrics = shownMetrics.filter(({ metric }) => metric !== mainMetric).slice(0, 2)
  const scopeLabel = scope && gearCategoryLabel(scope, language)
  const canAdd = !!onAddEquipment && !selection.historical
  const noActivities = totals?.activity_count?.value === 0
  const header = useRef<HTMLElement>(null)
  const statusMenu = !!gear && !selection.historical && !!onStatusChange
  // Phones fold the period behind a button naming it, unless something other than the full usage is
  // selected or the period has something to say.
  const rangeId = useId()
  const [rangeOpen, setRangeOpen] = useState(false)
  const rangeShown = selection.selection.preset !== 'all' || !selection.rangeValid || noActivities

  useEffect(() => {
    const element = header.current
    const page = element?.parentElement
    if (!element || !page) return
    function revealFocus(event: FocusEvent) {
      const target = event.target
      if (!element || !(target instanceof HTMLElement) || element.contains(target)) return
      if (!(element.compareDocumentPosition(target) & Node.DOCUMENT_POSITION_FOLLOWING)) return
      const edge = stickyHeaderOffset(document)
      const bounds = target.getBoundingClientRect()
      if (bounds.top < edge && bounds.bottom > 0) {
        // Browsers can already consider an element visible even when a sticky bar covers it.
        requestAnimationFrame(() => {
          if (document.activeElement !== target || !element.isConnected) return
          const obscured = stickyHeaderOffset(document) - target.getBoundingClientRect().top
          if (obscured > 0) window.scrollBy({ top: -obscured - 8, behavior: 'instant' })
        })
      }
    }
    page.addEventListener('focusin', revealFocus)
    return () => page.removeEventListener('focusin', revealFocus)
  }, [])

  return (
    <>
      <nav
        className="flex min-w-0 flex-wrap items-center justify-between gap-2 pb-1 sm:pb-3"
        aria-label={t('workshop.header.navigation')}
      >
        {/* Phones give the picker its own row, so the names in it stay readable. */}
        <div className="flex min-w-0 flex-wrap items-center gap-1 max-sm:w-full max-sm:flex-nowrap sm:gap-2">
          {/* Phones start the trail at the scope, which also leads to the equipment list. */}
          <Link to={inventoryHref} className={`${linkClass} ${gear && scopeLabel ? 'max-sm:hidden' : ''}`}>
            {/* The equipment list carries the same name as its entry in the workshop hub. */}
            {t('workshopOperations.workshop.sections.gearTitle')}
          </Link>
          {gear && scopeLabel && (
            <>
              <ChevronRight className="size-3.5 text-neutral-500 max-sm:hidden" aria-hidden="true" />
              {scopeHref ? (
                <Link to={scopeHref} className={`${linkClass} shrink-0 max-sm:max-w-24 max-sm:truncate`}>
                  {scopeLabel}
                </Link>
              ) : (
                <span className="shrink-0 text-sm text-neutral-600 max-sm:max-w-24 max-sm:truncate dark:text-neutral-400">
                  {scopeLabel}
                </span>
              )}
            </>
          )}
          {gear && (choices.length > 1 || canAdd) && onEquipmentChange && (
            <>
              <ChevronRight className="size-3.5 shrink-0 text-neutral-500" aria-hidden="true" />
              <select
                aria-label={t('workshop.header.selectEquipment')}
                className={`min-w-0 max-w-full cursor-pointer rounded bg-transparent py-1 text-sm font-medium max-sm:grow dark:bg-neutral-950 ${focus}`}
                value={gear.id}
                onChange={event => {
                  if (event.target.value === addEquipmentValue) onAddEquipment?.()
                  else onEquipmentChange(event.target.value)
                }}
              >
                {!choices.some(choice => choice.id === gear.id) && <option value={gear.id}>{gear.name}</option>}
                {choices.map(choice => {
                  const detail = nameDetails.get(choice.id)
                  return (
                    <option key={choice.id} value={choice.id}>
                      {detail ? `${choice.name} · ${detail}` : choice.name}
                    </option>
                  )
                })}
                {canAdd && <option value={addEquipmentValue}>{`＋ ${t('gearPages.actions.addGear')}`}</option>}
              </select>
            </>
          )}
        </div>
        {gear && !selection.historical && (
          <div className="flex flex-wrap gap-2">
            {onEdit && (
              <button type="button" className={secondaryClass} onClick={onEdit}>
                <Pencil className="size-3.5" aria-hidden="true" />
                {t('gearPages.actions.edit')}
              </button>
            )}
            {onStatusChange && (
              <select
                aria-label={t('gearPages.statusActions.change')}
                className={`${secondaryClass} bg-white max-sm:w-28 max-sm:px-2 dark:bg-neutral-900`}
                disabled={statusPending}
                value={gear.status}
                onChange={event => onStatusChange(event.target.value as GearStatus)}
              >
                {(['active', 'stored', 'retired'] as const).map(status => (
                  <option value={status} key={status}>
                    {t(`gearPages.status.${status}`)}
                  </option>
                ))}
              </select>
            )}
          </div>
        )}
      </nav>
      {/* The header scrolls away and only the tab bar of the page stays pinned, which leaves the
          list and the detail beside it the height of the screen. */}
      <header ref={header} className="space-y-2 py-1 sm:space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
          <div className="flex min-w-0 items-center gap-2.5 sm:gap-4">
            {gear && (
              <WorkshopGearPhoto
                documentId={photoDocumentId}
                scope={scope || 'other'}
                type={gear.type}
                suspension={suspension}
              />
            )}
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                <h1 className="wrap-anywhere text-xl font-semibold tracking-tight sm:text-3xl">
                  {gear?.name ?? t('navigation.workshop')}
                </h1>
                {statusLabel && (
                  // Phones name the status once, in its menu beside the breadcrumb.
                  <span
                    className={`rounded-md px-2 py-0.5 text-xs font-semibold ${gear?.status === 'active' ? 'bg-emerald-50 text-emerald-800 dark:bg-emerald-950/50 dark:text-emerald-300' : 'bg-neutral-100 text-neutral-700 dark:bg-neutral-800 dark:text-neutral-200'} ${statusMenu ? 'max-sm:hidden' : ''}`}
                  >
                    {statusLabel}
                  </span>
                )}
              </div>
              {details && (
                <p className="mt-1 hidden text-sm text-neutral-600 sm:block dark:text-neutral-400">{details}</p>
              )}
            </div>
          </div>
          {!rangeShown && (
            <button
              type="button"
              className={`inline-flex shrink-0 cursor-pointer items-center gap-1 rounded py-1 text-sm text-accent-DEFAULT sm:hidden ${focus}`}
              aria-expanded={rangeOpen}
              aria-controls={rangeId}
              onClick={() => setRangeOpen(open => !open)}
            >
              <CalendarDays className="size-4 shrink-0" aria-hidden="true" />
              {t(`workshop.range.presets.${selection.selection.preset}`)}{' '}
              <span className="sr-only">· {t('workshop.range.usage')}</span>
              <ChevronDown
                className={`size-4 transition-transform ${rangeOpen ? 'rotate-180' : ''}`}
                aria-hidden="true"
              />
            </button>
          )}
          {/* The period stands with the totals it changes. */}
          <div className="max-sm:contents sm:space-y-2">
            {totals && shownMetrics.length > 0 && (
              <dl className="flex flex-wrap gap-x-3 tabular-nums sm:gap-x-6">
                {shownMetrics.map(({ metric, label, icon: Icon }) => {
                  const main = metric === mainMetric
                  const compact = compactMetrics.findIndex(item => item.metric === metric)
                  const shown =
                    main || compact === 0 ? 'flex' : compact === 1 ? 'hidden min-[390px]:flex' : 'hidden sm:block'
                  return (
                    <div key={metric} className={`items-center gap-1 sm:block ${shown}`}>
                      <dt className="flex items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-400">
                        <Icon className="size-3.5" aria-hidden="true" />
                        <span className="max-sm:sr-only">{label ? t(label) : activityLabel(t, scope)}</span>
                      </dt>
                      <dd
                        className={
                          main ? 'text-sm font-semibold sm:text-lg' : 'text-sm font-medium sm:text-lg sm:font-semibold'
                        }
                      >
                        {formatWorkshopTotal(metric, totals, units)}
                      </dd>
                    </div>
                  )
                })}
              </dl>
            )}
            {totals && <OpeningNote totals={totals} metrics={shownMetrics.map(({ metric }) => metric)} zone={zone} />}
            <div id={rangeId} className={`max-sm:basis-full ${rangeShown || rangeOpen ? '' : 'max-sm:hidden'}`}>
              <UsagePeriod state={selection} zone={zone} scope="equipment" noActivities={noActivities} />
            </div>
          </div>
        </div>
        {showsReferenceDate(selection) && (
          <ReferenceDate state={selection} zone={zone} snapshotAt={snapshotAt} activityTitle={activityTitle} />
        )}
      </header>
      {children}
    </>
  )
}

const photoIcons = { bike: Bike, shoes: Footprints, winter: Snowflake, water: Waves, diving: Waves, apparel: Shirt }

function WorkshopGearPhoto({
  documentId,
  scope,
  type,
  suspension,
}: {
  documentId?: string
  scope: string
  type: string
  suspension?: boolean
}) {
  const { src, onError } = useDocumentImage(documentId)
  const Icon = photoIcons[scope as keyof typeof photoIcons] ?? Package
  const art = !src && gearArt({ type, scope, suspension })
  if (art) return <div className="h-9 w-[4.4rem] shrink-0 sm:h-20 sm:w-[9.7rem]">{art}</div>
  return (
    <div
      className={`flex size-9 shrink-0 items-center justify-center overflow-hidden rounded-lg bg-neutral-100 text-neutral-600 sm:h-20 dark:bg-neutral-900 dark:text-neutral-300 ${src ? 'sm:w-32' : 'sm:w-20'}`}
    >
      {src ? (
        <img src={src} alt="" onError={onError} className="size-full object-cover" />
      ) : (
        <Icon className="size-6 sm:size-8" aria-hidden="true" />
      )}
    </div>
  )
}
