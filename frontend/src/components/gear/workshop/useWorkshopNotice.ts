import { useTranslation } from 'react-i18next'
import type { WorkshopRow } from '@/api/workshop'
import { useCareSummary } from './careSummary'
import { attention, countTexts, reminder } from './maintenance/noticeState'
import type { WorkshopHeaderProps } from './WorkshopHeader'
import type { useWorkshopLinks } from './workshopLinks'

type HeaderNotice = NonNullable<WorkshopHeaderProps['notice']>

/**
 * Builds the "Today" line of the workshop header from the equipment row. The
 * server picks the first notice, so cards, list and header open the same one.
 * The counts are those of the maintenance plan.
 */
export function useWorkshopNotice(
  gear: WorkshopRow | undefined,
  links: Pick<ReturnType<typeof useWorkshopLinks>, 'openNotice' | 'openAll'>,
): HeaderNotice | undefined {
  const { t } = useTranslation()
  const care = useCareSummary()
  const page = gear?.notices
  if (!gear || !page) return undefined
  const gearId = gear.target.id
  const { first, counts } = page
  const level = first && attention(reminder(first))
  const open = {
    count: counts.due + counts.dueSoon + counts.unclear,
    summary: countTexts(counts, t).join(' · ') || undefined,
    onShowAll: () => links.openAll(gearId, 'all'),
  }
  if (!first || level === 'clarify') return { ...open, label: t('workshop.header.nothingDue') }
  const onOpen = () => links.openNotice({ ...first, gearId: first.gearId ?? gearId })
  // Planned work is no news for today, but it stays within reach.
  if (level === 'none') return { ...open, label: t('workshop.header.next', { task: care.label(first) }), onOpen }
  return { ...open, label: care.label(first), tone: level, onOpen }
}
