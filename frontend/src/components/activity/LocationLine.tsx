import type { Activity } from '@/api/types'
import { activityPlaceText } from '@/lib/activityFacts'

interface Props {
  activity: Activity
}

export function LocationLine({ activity }: Props) {
  const place = activityPlaceText(activity)
  if (!place) return null

  return (
    <p className="text-sm text-neutral-600 dark:text-neutral-400 flex items-center gap-1.5">
      <span className="text-base" aria-hidden>
        &#x1F4CD;
      </span>
      <span>{place}</span>
    </p>
  )
}
