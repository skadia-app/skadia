import { useSportColor } from '@/lib/globalSportSettings'
import { ExternalLink, MapPin } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { ActivityPreview } from '@/api/activitySummary'
import StaticTrackMap from '@/components/StaticTrackMap'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { activityFacts, activityPlaceText } from '@/lib/activityFacts'
import { displayActivityTitle } from '@/lib/activityTitle'
import { fmtDateTime } from '@/lib/format'
import { activitySportTuple, sportConflictTupleLabel } from '@/lib/sportConflict'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

interface ActivityPreviewSummaryProps {
  activity: ActivityPreview
  /** Shows the sport with its modifiers, where the surroundings do not name it. */
  showSport?: boolean
  /** Links the title to the activity in a new tab, so the current page keeps its state. */
  linked?: boolean
}

/** Tells which activity something is about: title, time, place, key figures and the shape of the track. */
export function ActivityPreviewSummary({ activity, showSport, linked }: ActivityPreviewSummaryProps) {
  const sportColor = useSportColor()
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const title = displayActivityTitle(activity, t('activities.row.noTitle'))
  const place = activityPlaceText(activity)
  const facts = activityFacts(activity, units)
  const sport = sportConflictTupleLabel(activitySportTuple(activity), supportedLanguageFrom(i18n.language))

  return (
    <div className="flex items-start gap-3">
      {activity.track_geojson && (
        <div className="w-24 shrink-0 sm:w-36">
          <StaticTrackMap
            geojsonStr={activity.track_geojson}
            color={sportColor(activity.sport_type)}
            trackOnly
            className="aspect-[5/3] rounded-lg"
          />
        </div>
      )}
      <div className="min-w-0 flex-1 space-y-0.5 text-xs text-neutral-500 dark:text-neutral-400">
        <p className="text-sm font-semibold break-words text-neutral-900 dark:text-neutral-100">
          {linked ? (
            <Link
              to={`/activities/${activity.id}`}
              target="_blank"
              rel="noreferrer"
              title={t('importQueue.actions.openActivityInNewTab')}
              className="hover:text-accent-DEFAULT hover:underline"
            >
              {title}
              <ExternalLink className="ml-1 inline h-3.5 w-3.5 align-[-2px] text-neutral-400" aria-hidden="true" />
            </Link>
          ) : (
            title
          )}
        </p>
        <p>
          {fmtDateTime(activity.started_at, activity.timezone, units.options.locale)}
          {showSport && ` · ${sport}`}
        </p>
        {place && (
          <p className="flex items-start gap-1">
            <MapPin className="mt-0.5 h-3 w-3 shrink-0" aria-hidden="true" />
            <span className="min-w-0 break-words">{place}</span>
          </p>
        )}
        {facts.main.length > 0 && (
          <p className="pt-0.5 text-sm font-medium text-neutral-800 tabular-nums dark:text-neutral-200">
            {facts.main.join(' · ')}
          </p>
        )}
        {facts.averages.length > 0 && <p className="tabular-nums">{facts.averages.join(' · ')}</p>}
      </div>
    </div>
  )
}
