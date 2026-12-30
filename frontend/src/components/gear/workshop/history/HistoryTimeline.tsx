import type { ComponentProps } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopInterval, WorkshopRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { secondaryClass } from '../controls'
import { LoadFailed, Loading } from '../readState'
import { nameOf } from '../rows'
import { Timeline } from '../Timeline'
import type { useRecords } from '../useRecords'
import { intervalGroups } from './historyGroups'
import { pageLoading } from './useHistorySections'

type TimelineProps = ComponentProps<typeof Timeline>

export function HistoryTimeline({
  rows,
  known,
  legacy,
  shown,
  schema,
  ...timeline
}: Pick<TimelineProps, 'query' | 'view' | 'positionLabel' | 'onSelect' | 'selection' | 'renderList'> & {
  shown: readonly WorkshopInterval[]
  schema: EffectiveGearSchema
  rows: readonly WorkshopRow[]
  known: readonly WorkshopRow[]
  legacy: ReturnType<typeof useRecords>
}) {
  const { t, i18n } = useTranslation()
  const names = (kind: string) =>
    new Map([...known, ...rows].filter(row => row.target.kind === kind).map(row => [row.target.id, nameOf(row)]))
  return (
    <>
      {shown.length > 0 && (
        <Timeline
          {...timeline}
          equipmentNames={names('gear')}
          partNames={names('part')}
          groupOf={intervalGroups(rows, schema, supportedLanguageFrom(i18n.language), t)}
        />
      )}
      {legacy.pending && <Loading />}
      {legacy.failed && <LoadFailed onRetry={legacy.retry} />}
      {legacy.more && !legacy.failed && (
        <button className={secondaryClass} type="button" disabled={pageLoading(legacy)} onClick={legacy.load}>
          {t('workshop.history.route.moreConflicts')}
        </button>
      )}
    </>
  )
}
