import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { RecordingGroup } from '@/api/types'
import { fetchValueReviewOpenParts, type ValueReviewPartKind } from '@/api/valueCheck'
import { canonicalUuid, sameId } from '@/lib/uuid'
import { sportLabel } from '@/lib/sportTaxonomy'
import { metricKey } from '@/lib/valueCheckLabels'
import { valueReviewOpenPartsQueryKey } from '@/lib/valueCheckQueryKeys'

const KIND_KEYS: Record<ValueReviewPartKind, string> = {
  multisport_child: 'valueCheck.parts.kind.multisportChild',
  group_secondary: 'valueCheck.parts.kind.groupSecondary',
  group_secondary_child: 'valueCheck.parts.kind.groupSecondaryChild',
  fusion_source: 'valueCheck.parts.kind.fusionSource',
}

const LINK_CLASS =
  'rounded-sm font-medium text-accent-DEFAULT hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'

interface ValueReviewPartsHintProps {
  /** The activity shown (the active device tab). */
  activityId: string
  labels: ReadonlyMap<string, string>
  recordingGroup?: RecordingGroup | null
  /** Switches the device tab; a part in the shown recording group opens there. */
  onActiveActivityChange?: (activityId: string) => void
}

/**
 * Points to the parts hidden under the activity (multisport parts, other
 * devices' recordings, sources of a merged activity) that have open value
 * check items: the activity list shows the activity for them, while each
 * part's value check is on its own page. Renders nothing without such parts.
 */
export function ValueReviewPartsHint({
  activityId,
  labels,
  recordingGroup,
  onActiveActivityChange,
}: ValueReviewPartsHintProps) {
  const { t } = useTranslation()
  const { data: parts } = useQuery({
    queryKey: valueReviewOpenPartsQueryKey(activityId),
    queryFn: () => fetchValueReviewOpenParts(activityId),
    // A decision on a part's own page changes this list; read it again when
    // the page is opened again.
    staleTime: 0,
  })
  if (!parts || parts.length === 0) return null

  return (
    <div className="mt-3 text-sm text-neutral-600 dark:text-neutral-400" data-testid="value-review-parts">
      <p>{t('valueCheck.parts.title', { count: parts.length })}</p>
      <ul className="mt-1 space-y-1">
        {parts.map(part => {
          const member =
            part.kind === 'group_secondary' &&
            recordingGroup?.members.find(m => sameId(m.activity_id, part.activity_id))
          const label = member
            ? (labels.get(canonicalUuid(member.activity_id)) ?? t('common.unknown'))
            : part.display_title?.trim() || sportLabel(part.sport_type, part.sub_type)
          return (
            <li key={part.activity_id} className="flex flex-wrap items-baseline gap-x-1.5">
              {member && onActiveActivityChange ? (
                <button
                  type="button"
                  className={`${LINK_CLASS} cursor-pointer`}
                  onClick={() => onActiveActivityChange(member.activity_id)}
                >
                  {label}
                </button>
              ) : (
                <Link to={`/activities/${part.activity_id}`} className={LINK_CLASS}>
                  {label}
                </Link>
              )}
              <span className="text-neutral-500 dark:text-neutral-400">
                {t(KIND_KEYS[part.kind])} · {part.metrics.map(m => t(metricKey(m))).join(', ')}
              </span>
            </li>
          )
        })}
      </ul>
    </div>
  )
}
