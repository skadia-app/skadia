// Notice of the route planner panel when a route could not be calculated:
// says why (no way, no routing data, routing service down, took too long,
// other error) and, for a failed segment, offers to calculate it again or to
// draw it offroad instead. A drawing that a way was to replace is still there.
// Without routing data, the notice names the router that has none, and
// admins get a link (in a new tab, so the planning stays) that adds the area
// with that router's feature in the Daten tab.
import { useQuery } from '@tanstack/react-query'
import { Trans, useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { getAdminSettings } from '@/api/adminSettings'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import { maxBBoxSqDegFrom } from '@/api/geodata'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { GEODATA_ADMIN_PATH } from '@/components/geodata/AvailableRegions'
import { featureLabel } from '@/components/geodata/geodataLabels'
import type { RouteCalculationError, RoutingEngine, RoutingFailureStatus, SegmentKey } from '@/hooks/useRoutePlanner'
import { isDrawn, legEnds } from '@/hooks/routePlanner/geometry'
import { useUser } from '@/providers/UserProvider'
import { ROUTING_ENGINE_FEATURE, routingDataAdminLink } from './routingDataLink'

/** Names of the routers, as on the router switch of the panel. */
const ROUTER_NAME: Record<RoutingEngine, string> = { badrouter: 'BadRouter', brouter: 'BRouter' }

/** i18n keys of the title and the explanation per failure. */
const FAILURE_TEXT: Record<RoutingFailureStatus, { title: string; description: string }> = {
  no_route: { title: 'routePlanner.panel.noRouteFound', description: 'routePlanner.panel.noRouteDescription' },
  no_data: {
    title: 'routePlanner.panel.failure.noDataTitle',
    description: 'routePlanner.panel.failure.noDataDescription',
  },
  brouter_unavailable: {
    title: 'routePlanner.panel.failure.unavailableTitle',
    description: 'routePlanner.panel.failure.unavailableDescription',
  },
  timeout: {
    title: 'routePlanner.panel.failure.timeoutTitle',
    description: 'routePlanner.panel.failure.timeoutDescription',
  },
  error: {
    title: 'routePlanner.panel.failure.errorTitle',
    description: 'routePlanner.panel.failure.errorDescription',
  },
  unavailable: {
    title: 'routePlanner.panel.failure.routerMissingTitle',
    description: 'routePlanner.panel.failure.routerMissingDescription',
  },
}

const SECONDARY_BUTTON =
  'px-2 py-1.5 rounded-md border border-amber-300 dark:border-amber-700 text-amber-700 dark:text-amber-400 text-xs font-medium hover:bg-amber-100 dark:hover:bg-amber-900/30 transition-colors cursor-pointer'

export interface RouteFailureNoticeProps {
  error: RouteCalculationError
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  onMakeSegmentOffroad: (key: SegmentKey) => void
  /** Calculates the failed segments again. */
  onRetry?: () => void
  onDismiss?: () => void
  /**
   * BadRouter is offered here: with it the planner offers two routers, and
   * an unreachable BRouter can be replaced by the other one.
   */
  badRouterAvailable?: boolean
}

/** Whether `key` still names two neighbouring waypoints without a drawing between them. */
function canBeDrawn(waypoints: RouteWaypoint[], segments: RouteSegment[], key: SegmentKey): boolean {
  const isDrawnAlready = segments.some(s => s.from_waypoint === key.from && s.to_waypoint === key.to && isDrawn(s))
  return !isDrawnAlready && legEnds(waypoints, key.from, key.to) !== null
}

export default function RouteFailureNotice({
  error,
  waypoints,
  segments,
  onMakeSegmentOffroad,
  onRetry,
  onDismiss,
  badRouterAvailable = false,
}: RouteFailureNoticeProps) {
  const { t } = useTranslation()
  const { isAdmin } = useUser()
  const offersAdminLink = isAdmin && error.kind === 'routing' && error.status === 'no_data'
  // The largest rectangle an area may have: the link's rectangle keeps to it,
  // so the Daten tab need not shrink it away from the points.
  const { data: adminSettings } = useQuery({
    queryKey: ADMIN_SETTINGS_KEY,
    queryFn: getAdminSettings,
    enabled: offersAdminLink,
    staleTime: 60_000,
  })

  // Admins can add the missing area: the link opens the add dialog of the
  // Daten tab on it, or the Daten tab itself when no point is named. Until
  // the limit is known, the rectangle holds only the first point.
  const prefillLink =
    offersAdminLink && error.kind === 'routing'
      ? routingDataAdminLink(error.noDataPoints, error.engine, adminSettings ? maxBBoxSqDegFrom(adminSettings) : 0)
      : null
  const adminLink = offersAdminLink ? (prefillLink ?? GEODATA_ADMIN_PATH) : null

  // The other router is suggested only when the planner offers two.
  const otherRouterOffered = error.kind === 'routing' && (error.engine === 'badrouter' || badRouterAvailable)
  const description = (status: RoutingFailureStatus) =>
    status === 'brouter_unavailable' && otherRouterOffered
      ? t('routePlanner.panel.failure.unavailableSwitchDescription')
      : t(FAILURE_TEXT[status].description)
  const text =
    error.kind === 'routing'
      ? {
          title: t(FAILURE_TEXT[error.status].title, { router: ROUTER_NAME[error.engine] }),
          description: description(error.status),
        }
      : { title: error.message, description: null }
  const segment: SegmentKey | null =
    error.kind === 'routing' && error.source === 'segment'
      ? { from: error.fromWaypointId, to: error.toWaypointId }
      : null
  const offroadSegment = segment && canBeDrawn(waypoints, segments, segment) ? segment : null

  return (
    <div
      role="alert"
      className="mx-3 mb-2 rounded-lg bg-amber-50 dark:bg-amber-950/30 border border-amber-200 dark:border-amber-800 px-3 py-2.5"
    >
      <p className="text-xs text-amber-800 dark:text-amber-300 font-medium mb-2">{text.title}</p>
      {adminLink && error.kind === 'routing' ? (
        <p className="text-[10px] text-amber-600 dark:text-amber-400 mb-2.5">
          <Trans
            i18nKey={
              prefillLink
                ? 'routePlanner.panel.failure.noDataAdminDescription'
                : 'routePlanner.panel.failure.noDataAdminGeneralDescription'
            }
            values={{ feature: featureLabel(ROUTING_ENGINE_FEATURE[error.engine]) }}
            components={{
              // A new tab: the planning lives only in this page and would be
              // lost by leaving it.
              a: (
                <Link
                  to={adminLink}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-accent-DEFAULT hover:underline"
                />
              ),
            }}
          />
        </p>
      ) : (
        text.description && <p className="text-[10px] text-amber-600 dark:text-amber-400 mb-2.5">{text.description}</p>
      )}
      {error.kind === 'routing' && error.source === 'saved_route' && (
        <p className="text-[10px] text-amber-600 dark:text-amber-400 mb-2.5">
          {t('routePlanner.panel.failure.savedRouteKept')}
        </p>
      )}
      <div className="flex flex-wrap gap-2">
        {offroadSegment && (
          <button
            type="button"
            onClick={() => onMakeSegmentOffroad(offroadSegment)}
            className="flex-1 px-2 py-1.5 rounded-md bg-amber-500 text-white text-xs font-medium hover:bg-amber-600 transition-colors cursor-pointer"
          >
            {t('routePlanner.panel.createOffroadSegment')}
          </button>
        )}
        {segment && onRetry && (
          <button type="button" onClick={onRetry} className={SECONDARY_BUTTON}>
            {t('common.retry')}
          </button>
        )}
        <button type="button" onClick={() => onDismiss?.()} className={SECONDARY_BUTTON}>
          {offroadSegment ? t('routePlanner.panel.cancel') : t('routePlanner.panel.close')}
        </button>
      </div>
    </div>
  )
}
