import { useTranslation } from 'react-i18next'
import type { WorkshopDirectSpan, WorkshopMountUse, WorkshopPreview, WorkshopRow, WorkshopTarget } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatChangeInstant } from './dates'
import { markReading } from './format'
import { positionLabels } from './positionLabels'
import { mountedOn } from './rows'

/** Says how many parts stay on equipment that is retired. */
export function StaysMounted({ preview, rows }: { preview: WorkshopPreview; rows: readonly WorkshopRow[] }) {
  const { t } = useTranslation()
  const moved = new Set(preview.operations?.flatMap(op => op.data?.moves?.map(move => move.partId) ?? []))
  return preview.operations?.map(op => {
    if (op.kind !== 'status' || op.target.kind !== 'gear' || op.data?.state !== 'retired') return null
    const count = mountedOn(rows, op.target.id).filter(
      row => !moved.has(row.target.id) && !(row.at.parentId && moved.has(row.at.parentId)),
    ).length
    return count ? (
      <p key={op.id} className="text-sm">
        {t('workshop.equipment.status.stays', { count })}
      </p>
    ) : null
  })
}

export function MountChanges({
  preview,
  zone,
  name,
  rows,
}: {
  preview: WorkshopPreview
  zone: string
  name: (t: WorkshopTarget) => string | undefined
  rows: readonly WorkshopRow[]
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const position = positionLabels(rows, schema, supportedLanguageFrom(i18n.language))
  const created = new Map(
    preview.operations?.flatMap(o => (o.data?.identity ? [[o.target.id, o.data.identity.name] as const] : [])),
  )
  const label = (kind: string, id: string) =>
    created.get(id) ??
    name({ kind, id }) ??
    t(kind === 'gear' ? 'workshop.costs.fields.unknownGear' : 'workshop.costs.fields.unknownPart')
  const instant = (value: string) => formatChangeInstant(value, i18n.language, zone)
  const change = preview.mountImpact
  if (!change || ![change.before, change.after].some(v => v.direct?.length || v.effective?.length)) return null
  return (
    <section className="space-y-2 text-sm">
      <h3 className="font-medium">{t('workshop.shell.mounts')}</h3>
      <div className="grid gap-3 sm:grid-cols-2">
        {(['before', 'after'] as const).map(key => {
          const data = change[key]
          return (
            <div key={key} className="min-w-0 rounded-lg bg-neutral-50 p-3 dark:bg-neutral-900">
              <h4 className="font-medium">{t(`workshop.changes.preview.${key}`)}</h4>
              <ul className="divide-y divide-neutral-200 dark:divide-neutral-700">
                {data.direct?.map((d, i) => {
                  // The mounting this attachment continues, where its place is documented only from its start.
                  const mounting = data.effective?.find(
                    e =>
                      e.partId === d.partId && !!e.positionFrom && Date.parse(e.positionFrom) === Date.parse(d.start),
                  )
                  return (
                    <li className="py-2 wrap-anywhere" key={i}>
                      {label('part', d.partId)} →{' '}
                      {d.parentId ? label('part', d.parentId) : d.gearId ? label('gear', d.gearId) : '—'}
                      {d.slot && (
                        <span className="text-xs text-neutral-600 dark:text-neutral-400">
                          {' · '}
                          {position(d.slot)}
                        </span>
                      )}
                      <p className="text-xs text-neutral-500">
                        {instant(mounting?.start ?? d.start)} – {d.end ? instant(d.end) : t('workshop.header.today')}
                      </p>
                      {mounting && (
                        <p className="text-xs text-neutral-500">
                          {t('workshop.changes.preview.positionFrom', { at: instant(d.start) })}
                        </p>
                      )}
                      <MountUsage use={mounting ?? data.effective?.find(e => sameMounting(d, e))} />
                    </li>
                  )
                })}
                {data.effective
                  ?.filter(e => !data.direct?.some(d => d.gearId === e.gearId && sameMounting(d, e)))
                  .map((s, i) => (
                    <li key={'e' + i} className="py-2 wrap-anywhere">
                      {label('part', s.partId)} → {label('gear', s.gearId)}
                      <p className="text-xs text-neutral-500">
                        {instant(s.start)} – {s.end ? instant(s.end) : t('workshop.header.today')}
                      </p>
                      <MountUsage use={s} />
                    </li>
                  ))}
              </ul>
              {!data.direct?.length && !data.effective?.length && '—'}
            </div>
          )
        })}
      </div>
      {!preview.operations?.some(op => op.kind === 'merge') && (
        <p className="text-neutral-600 dark:text-neutral-400">{t('workshop.shell.cancelLater')}</p>
      )}
    </section>
  )
}

function sameMounting(direct: WorkshopDirectSpan, use: WorkshopMountUse) {
  return direct.partId === use.partId && direct.start === use.start && direct.end === use.end
}

/** What the activities prove for one mounting. */
function MountUsage({ use }: { use?: WorkshopMountUse }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  if (use?.activities === undefined) return null
  const { activities, distanceM, movingTimeS, totals } = use
  return (
    <p className="text-xs tabular-nums text-neutral-600 dark:text-neutral-400">
      {[
        markReading(totals?.activity_count, (count = activities) =>
          t('workshop.header.activityCount.other', { count }),
        ),
        !!distanceM &&
          markReading(totals?.distance_m, (value = distanceM) => formatUsageMetric('distance_m', value, units)),
        !!movingTimeS &&
          markReading(totals?.moving_time_s, (value = movingTimeS) => formatUsageMetric('moving_time_s', value, units)),
      ]
        .filter(Boolean)
        .join(' · ')}
    </p>
  )
}
