import { useTranslation } from 'react-i18next'
import type { WorkshopActivityRef, WorkshopExchange } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { mutedClass } from '../controls'
import { partDate } from '../dates'
import { formatWorkshopTotal } from '../format'
import { partStatusLabels } from '../partPresentation'
import { ActivityLink, Arrow, historyTargetName, TargetLink, type FactProps } from './HistoryFacts'
import { leadingMetric, type PlaceChange } from './historyEvents'

/** Old and new part per place, then once per device its reading and the activities around the change. */
export function ExchangeList({ exchanges, ...props }: FactProps & { exchanges: readonly PlaceChange[] }) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const name = (kind: 'part' | 'gear', id: string) => historyTargetName({ kind, id }, props.rows, props.targetLabel, t)
  const devices = [
    ...new Map(
      exchanges.flatMap(item => (item.to ? [item, item.to] : [item])).map(item => [item.gearId ?? '', item]),
    ).values(),
  ]
  const place = ({ gearId, parentId, position, slot }: WorkshopExchange) => {
    const key = position ?? slot
    return (
      <>
        {gearId && <TargetLink target={{ kind: 'gear', id: gearId }} {...props} />}
        {parentId && <span>{t('workshop.history.event.inPart', { name: name('part', parentId) })}</span>}
        {key && <span>{props.positionLabel?.(key) ?? key}</span>}
      </>
    )
  }
  return (
    <>
      <ul className="space-y-2">
        {exchanges.map(item => {
          const { removedPartId, mountedPartId, removedSince, removedTotals, to } = item
          const metric = leadingMetric(removedTotals)
          return (
            <li key={`${removedPartId}:${mountedPartId}:${item.slot}`} className="space-y-0.5 wrap-anywhere">
              <p className="flex flex-wrap items-baseline gap-x-2">
                {removedPartId && <TargetLink target={{ kind: 'part', id: removedPartId }} {...props} />}
                {removedPartId && mountedPartId ? (
                  <Arrow label={t('workshop.history.event.replacedBy')} />
                ) : (
                  removedPartId && !to && <span>{t('workshop.history.event.detached')}</span>
                )}
                {mountedPartId && <TargetLink target={{ kind: 'part', id: mountedPartId }} {...props} />}
                {!removedPartId && <span>{t(partStatusLabels.mounted)}</span>}
              </p>
              <p className={`flex flex-wrap gap-x-2 ${mutedClass}`}>
                {place(item)}
                {to && (
                  <>
                    <Arrow label={t('workshop.history.event.movedTo')} />
                    {place(to)}
                  </>
                )}
              </p>
              {removedPartId && removedSince && metric && (
                <p className={mutedClass}>
                  {t('workshop.history.event.removedUsage', {
                    name: name('part', removedPartId),
                    date: partDate(removedSince, props.zone, i18n.language),
                    value: formatWorkshopTotal(metric, removedTotals ?? {}, units),
                  })}
                </p>
              )}
            </li>
          )
        })}
      </ul>
      {devices.map(({ gearId, gearTotals, before, after }) => {
        const metric = leadingMetric(gearTotals)
        if (!gearId) return null
        return (
          <div key={gearId} className={`space-y-0.5 ${mutedClass}`}>
            {metric && (
              <p>
                {t('workshop.history.event.gearReading', {
                  name: name('gear', gearId),
                  value: formatWorkshopTotal(metric, gearTotals ?? {}, units),
                })}
              </p>
            )}
            {before && <NearbyActivity label={t('workshop.history.event.before')} activity={before} {...props} />}
            {after && <NearbyActivity label={t('workshop.history.event.after')} activity={after} {...props} />}
          </div>
        )
      })}
    </>
  )
}

function NearbyActivity({ label, activity, ...props }: FactProps & { label: string; activity: WorkshopActivityRef }) {
  const { t, i18n } = useTranslation()
  return (
    <p className="flex flex-wrap items-baseline gap-x-2">
      <span>{label}</span>
      <ActivityLink
        id={activity.activityId}
        title={props.activityLabel?.(activity.activityId) || t('workshop.history.activity.untitled')}
        {...props}
      />
      <span className="tabular-nums">{partDate(activity.startedAt, props.zone, i18n.language)}</span>
    </p>
  )
}
