import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { GearAssignmentBlock } from '@/api/workshopGuard'

/**
 * Explains why gear cannot be assigned to an activity and leads to its page,
 * where the history can be corrected. `newTab` keeps an unsaved form open.
 */
export default function GearAssignmentBlocked({
  block,
  gearId,
  name,
  newTab = false,
}: {
  block: GearAssignmentBlock
  gearId: string
  name: string
  newTab?: boolean
}) {
  const { t } = useTranslation()
  return (
    <>
      <p className="wrap-anywhere">{t(`activityGear.blocked.${block}`, { name })}</p>
      <Link
        to={`/gear/${encodeURIComponent(gearId)}`}
        target={newTab ? '_blank' : undefined}
        rel={newTab ? 'noopener' : undefined}
        className="mt-1 inline-block wrap-anywhere font-medium underline"
      >
        {t('activityGear.blocked.open', { name })}
        {newTab && <span className="sr-only"> {t('workshop.identity.links.newTab')}</span>}
      </Link>
    </>
  )
}
