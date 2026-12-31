import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Info } from 'lucide-react'
import type { ClosureOnRoute } from '@/hooks/routePlanner/routeClosures'
import type { RouteClosuresState } from '@/hooks/useRouteClosures'
import { Spinner } from '@/components/ui/Spinner'
import { fmtDateTime, fmtDay } from '@/lib/format'
import { SUMMIT_MARKER_VIEWBOX } from '@/lib/summitMarkers'
import { CLOSED_SIGN } from '@/lib/trailClosures'
import { formatDistanceRange } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import { usePeriod } from './TrailClosureCard'
import { useClosureTitle } from './useClosureStrip'

const LINK = 'shrink-0 cursor-pointer text-accent-DEFAULT hover:underline pointer-coarse:py-1.5'

/** The same sign as on the map. */
function ClosedSign({ soon }: { soon: boolean }) {
  return (
    <svg
      viewBox={`0 0 ${SUMMIT_MARKER_VIEWBOX} ${SUMMIT_MARKER_VIEWBOX}`}
      className={cn('h-4 w-4 shrink-0', soon && 'opacity-60')}
      aria-hidden
    >
      {CLOSED_SIGN.map(part => (
        <path key={part.d} {...part} fill={part.fill ?? 'none'} />
      ))}
    </svg>
  )
}

function ClosureRow({ found, onOpen }: { found: ClosureOnRoute; onOpen: () => void }) {
  const { t, i18n } = useTranslation()
  const { options } = useUnitFormatters()
  const { closure, soon, stretches } = found
  const title = useClosureTitle()(found)
  const period = usePeriod(closure)
  const [{ fromM, toM }] = stretches
  const { unit, from, to } = formatDistanceRange(fromM, toM, options)
  const place =
    from === to ? t('map.routeClosures.at', { unit, at: from }) : t('map.routeClosures.range', { unit, from, to })
  // Everybody is concerned unless the source says otherwise.
  const concerned = closure.activities.includes('access')
    ? null
    : new Intl.ListFormat(i18n.language, { type: 'conjunction' }).format(
        closure.activities.map(activity => t(`map.closures.activities.${activity}`)),
      )
  const facts = [
    period,
    ...(concerned ? [t('map.routeClosures.only', { activities: concerned })] : []),
    stretches.length > 1 ? `${place} ${t('map.routeClosures.more', { count: stretches.length - 1 })}` : place,
  ]
  return (
    <button
      type="button"
      onClick={onOpen}
      className="flex w-full cursor-pointer items-center gap-2 px-3 py-1.5 text-left hover:bg-amber-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT dark:hover:bg-amber-900/40"
    >
      <ClosedSign soon={soon} />
      <span className="flex min-w-0 flex-1 flex-col @xl:flex-row @xl:items-baseline @xl:gap-x-2">
        <span className="flex min-w-0 items-baseline gap-1.5 @xl:min-w-40 @xl:shrink-100">
          {soon && (
            <span className="shrink-0 rounded border border-amber-400 px-1 dark:border-amber-600">
              {t('map.closures.startsOn', { date: fmtDay(closure.first_day) })}
            </span>
          )}
          <span lang={title.foreign ?? undefined} title={title.text} className="truncate font-semibold">
            {title.text}
          </span>
        </span>
        <span>{facts.join(' · ')}</span>
      </span>
    </button>
  )
}

function Note({ children }: { children: ReactNode }) {
  return (
    <div className="flex items-center gap-2 px-3 py-1.5 text-neutral-600 dark:text-neutral-400">
      <Info className="h-4 w-4 shrink-0" aria-hidden />
      <div className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-2">{children}</div>
    </div>
  )
}

/** Why the closures shown may not be all. */
function Uncertainties({ state, partial }: { state: RouteClosuresState; partial: boolean }) {
  const { t } = useTranslation()
  const { staleSince, neverLoaded, failed, retry } = state
  return (
    <>
      {failed && (
        <Note>
          <span>{t('map.routeClosures.failed')}</span>
          {retry && (
            <button type="button" className={LINK} onClick={retry}>
              {t('common.retry')}
            </button>
          )}
        </Note>
      )}
      {neverLoaded && <Note>{t('map.routeClosures.neverLoaded')}</Note>}
      {staleSince && <Note>{t('map.routeClosures.stale', { date: fmtDateTime(staleSince) })}</Note>}
      {partial && <Note>{t('map.routeClosures.partial')}</Note>}
    </>
  )
}

/**
 * Warns of closed trails on the planned route, above its elevation profile.
 * Finding none shows nothing: that does not mean that all trails are open.
 */
export function RouteClosureStrip({
  state,
  hasGaps,
  showsAll,
  toggleAll,
  compact,
  onOpen,
}: {
  state: RouteClosuresState
  /** Some legs have no line that could be checked. */
  hasGaps: boolean
  showsAll: boolean
  toggleAll: () => void
  compact: boolean
  onOpen: (found: ClosureOnRoute) => void
}) {
  const { t } = useTranslation()
  const { closures, staleSince, neverLoaded, failed, checking, checked } = state
  const limit = compact ? 1 : 3
  const shown = showsAll ? closures : closures.slice(0, limit)
  const partial = hasGaps && checked
  const visible = closures.length > 0 || staleSince || neverLoaded || failed || partial
  if (!visible) return null
  return (
    <section
      aria-label={t('map.routeClosures.title')}
      aria-busy={checking}
      className={cn(
        '@container relative flex-shrink-0 border-t text-xs',
        closures.length > 0
          ? 'border-amber-200 bg-amber-50 text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-100'
          : 'border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-900',
      )}
    >
      {closures.length > 0 && (
        <ul className={cn(showsAll && 'max-h-40 overflow-y-auto')}>
          {shown.map(found => (
            <li key={found.closure.id}>
              <ClosureRow found={found} onOpen={() => onOpen(found)} />
            </li>
          ))}
        </ul>
      )}
      {closures.length > limit && (
        <button type="button" aria-expanded={showsAll} className={cn(LINK, 'px-3 pb-1.5 pl-9')} onClick={toggleAll}>
          {showsAll ? t('map.routeClosures.showLess') : t('map.routeClosures.showAll', { count: closures.length })}
        </button>
      )}
      <Uncertainties state={state} partial={partial} />
      {checking && (
        <span
          className="absolute top-2 right-2 text-neutral-500 dark:text-neutral-400"
          title={t('map.routeClosures.checking')}
        >
          <Spinner className="h-3 w-3" />
        </span>
      )}
    </section>
  )
}
