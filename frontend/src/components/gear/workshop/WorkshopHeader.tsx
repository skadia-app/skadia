import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import {
  Activity,
  Bike,
  CalendarCheck,
  CalendarDays,
  ChevronDown,
  Footprints,
  MoveHorizontal,
  Package,
  Shirt,
  Snowflake,
  Timer,
  TrendingDown,
  TrendingUp,
  Waves,
  type LucideIcon,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { Gear } from '@/api/types'
import type { WorkshopMetric, WorkshopTotals } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { gearTypeLabel, gearTypeScope } from '@/lib/gearSchemaHelpers'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { activityLabel } from './activityLabel'
import { formatWorkshopTotal } from './format'
import { equipmentMetrics } from './partPresentation'
import type { useWorkshopSelection } from './selection'
import { gearArt } from './gearArt'
import { stickyHeaderOffset } from './stickyOffset'
import { OpeningNote } from './OpeningNote'
import { ReferenceDate, showsReferenceDate, UsagePeriod } from './WorkshopRange'
import { brandModelName } from './identityCodes'
import { useDocumentImage } from './useDocumentImage'

export interface WorkshopHeaderProps {
  gear?: Gear
  totals?: WorkshopTotals
  selection: ReturnType<typeof useWorkshopSelection>
  zone?: string
  snapshotAt?: string
  /** Title of the activity the equipment is shown at, when opened from an activity. */
  activityTitle?: string
  /** The photo every list shows for the equipment. */
  photoDocumentId?: string
  /** The equipment has a rear shock, shown in its drawing. */
  suspension?: boolean
  children?: ReactNode
}

const focus = 'focus-visible:outline-2 focus-visible:outline-accent-DEFAULT'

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
  totals,
  selection,
  zone,
  snapshotAt,
  activityTitle,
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
  const leading = gear ? equipmentMetrics(schema, gear.type, gear.scope) : []
  // Equipment that measures no distance starts with its own readings; the others keep the common order.
  const rank = ({ metric }: { metric: WorkshopMetric }) =>
    leading[0] === 'use_days' && leading.includes(metric) ? leading.indexOf(metric) : leading.length
  const shownMetrics = metrics.filter(({ metric }) => totals?.[metric] !== undefined).sort((a, b) => rank(a) - rank(b))
  const mainMetric = shownMetrics[0]?.metric
  // Phones keep the main metric and one more, from 390 px two more, in one compact row.
  const compactMetrics = shownMetrics.filter(({ metric }) => metric !== mainMetric).slice(0, 2)
  const noActivities = totals?.activity_count?.value === 0
  const header = useRef<HTMLElement>(null)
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
                  <span
                    className={`rounded-md px-2 py-0.5 text-xs font-semibold ${gear?.status === 'active' ? 'bg-emerald-50 text-emerald-800 dark:bg-emerald-950/50 dark:text-emerald-300' : 'bg-neutral-100 text-neutral-700 dark:bg-neutral-800 dark:text-neutral-200'}`}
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
