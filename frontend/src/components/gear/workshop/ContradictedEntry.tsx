import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { WorkshopTarget } from '@/api/workshop'
import type { WorkshopWriteProblem } from '@/api/workshopGuard'
import { formatChangeInstant } from './dates'
import { previewLabel } from './previewNames'
import { workshopHistoryHref } from './workshopLinks'

/**
 * Names the recorded entry that a refused change contradicts. It opens beside the page, because the entered change
 * stays open and unsaved.
 */
export function ContradictedEntry({
  problem,
  zone,
  targetLabel,
}: {
  problem: WorkshopWriteProblem | undefined
  zone?: string
  targetLabel?: (target: WorkshopTarget) => string | undefined
}) {
  const { t, i18n } = useTranslation()
  const entry = problem?.kind === 'invalid' ? problem.entry : undefined
  if (!entry) return null
  const { target, operationId, at } = entry
  const name =
    previewLabel(entry, targetLabel)(target) ??
    t(`workshop.costs.fields.${target.kind === 'gear' ? 'unknownGear' : 'unknownPart'}`)
  return (
    <span className="mt-1 block">
      {at && zone
        ? t('workshop.problems.entryAt', { name, at: formatChangeInstant(at, i18n.language, zone) })
        : t('workshop.problems.entry', { name })}{' '}
      <Link
        to={workshopHistoryHref(target, operationId)}
        target="_blank"
        rel="noopener"
        className="font-medium underline underline-offset-2"
      >
        {t('workshop.problems.openEntry')}
      </Link>
    </span>
  )
}
