import { useState } from 'react'
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import type { AvalancheService, AvalancheStatus, NoticeSourceStatus } from '@/api/geoNotices'
import { DangerLevel } from '@/components/map/DangerLevel'
import { NoticeCredit } from '@/components/map/NoticeCredit'
import { useAvalancheStatus, useServerTime } from '@/hooks/useGeoNoticeStatus'
import { DANGER_LEVELS } from '@/lib/avalancheReports'
import { fmtDateTime, formatList } from '@/lib/format'
import { LayerNote } from './LayerNote'
import { LayerRow } from './LayerRow'
import type { RowDragProps } from './useLayerDrag'

const areaName = (t: TFunction, id: string) => t(`map.avalanche.areas.${id}`)

/** What is missing from a source at the moment. */
function SourceNotes({
  source,
  services,
  now,
}: {
  source: NoticeSourceStatus
  services: AvalancheService[]
  now: number
}) {
  const { t } = useTranslation()
  const names = formatList(services.map(({ id }) => areaName(t, id)))
  if (source.last_success === null) return <p>{t('map.avalanche.neverLoaded', { names })}</p>
  // A service can be missing from a source that still has the others.
  const outdated = new Map<string, string[]>()
  for (const { id, stale, last_success } of services)
    if (stale && last_success) outdated.set(last_success, [...(outdated.get(last_success) ?? []), areaName(t, id)])
  return (
    <>
      {[...outdated].map(([date, areas]) => (
        <p key={date}>{`${formatList(areas)}: ${t('map.avalanche.stale', { date: fmtDateTime(date) })}`}</p>
      ))}
      {services.map(({ id, until, unknown_regions }) => (
        <div key={id}>
          {until === null ? (
            <p>{t('map.avalanche.noReport', { name: areaName(t, id) })}</p>
          ) : (
            Date.parse(until) / 1000 <= now && (
              <p>{t('map.avalanche.lastReport', { name: areaName(t, id), date: fmtDateTime(until) })}</p>
            )
          )}
          {unknown_regions > 0 && (
            <p>{t('map.avalanche.unknownRegions', { name: areaName(t, id), count: unknown_regions })}</p>
          )}
        </div>
      ))}
    </>
  )
}

function Legend() {
  const { t } = useTranslation()
  return (
    <div className="space-y-1">
      <ul className="space-y-0.5">
        {DANGER_LEVELS.map(level => (
          <li key={level} className="flex items-center gap-2">
            <DangerLevel level={level} />
            {t(`map.avalanche.levels.${level}`)}
          </li>
        ))}
        <li className="flex items-center gap-2">
          <span
            aria-hidden="true"
            className="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded border border-dashed border-neutral-500 bg-neutral-500/20 font-semibold"
          >
            ?
          </span>
          {t('map.avalanche.gap')}
        </li>
        <li className="flex items-center gap-2">
          <span aria-hidden="true" className="h-5 w-5 shrink-0 rounded border border-neutral-400" />
          {t('map.avalanche.noLevelArea')}
        </li>
      </ul>
      <p>{t('map.avalanche.highest')}</p>
      <p>{t('map.avalanche.click')}</p>
    </div>
  )
}

function Sources({ status: { sources, services } }: { status: AvalancheStatus }) {
  const { t } = useTranslation()
  return (
    <div>
      <p>{t('map.avalanche.covered', { names: formatList(services.map(({ id }) => areaName(t, id))) })}</p>
      <ul className="mt-1 space-y-1 [overflow-wrap:anywhere]">
        {sources.flatMap(({ key, name, url, credits }) =>
          credits.map(credit => (
            <li key={`${key} ${credit.author.name}`}>
              <NoticeCredit credit={credit} source={{ name, url }} />
            </li>
          )),
        )}
        {services.map(
          ({ id, name, feedback }) =>
            feedback && (
              <li key={id}>
                <a
                  href={feedback}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-accent-DEFAULT hover:underline"
                >
                  {t('map.avalanche.feedback', { name })}
                </a>
              </li>
            ),
        )}
      </ul>
    </div>
  )
}

export function AvalancheReportsRow({
  drag,
  shown,
  onChange,
  label,
}: {
  drag: RowDragProps
  shown: boolean
  onChange: (shown: boolean) => void
  label: string
}) {
  const [expanded, setExpanded] = useState(false)
  const { t } = useTranslation()
  const { data: status, isError } = useAvalancheStatus(shown || expanded)
  const now = useServerTime(status?.clockOffset ?? 0, 60)

  return (
    <div>
      <LayerRow
        drag={drag}
        checked={shown}
        onChange={onChange}
        label={label}
        expanded={expanded}
        onToggleOptions={() => setExpanded(e => !e)}
      />
      {(shown || expanded) && (
        <LayerNote>
          {isError && <p>{t('map.closures.statusFailed')}</p>}
          {status?.sources.map(source => (
            <SourceNotes
              key={source.key}
              source={source}
              services={status.services.filter(service => service.source === source.key)}
              now={now}
            />
          ))}
        </LayerNote>
      )}
      {expanded && (
        <div className="ml-9 mr-2 mb-1 space-y-1.5 border-l border-neutral-200 py-1 pl-3 text-[11px] text-neutral-600 dark:border-neutral-700 dark:text-neutral-300">
          <Legend />
          <p>{t('map.avalanche.noGuarantee')}</p>
          {status && <Sources status={status} />}
        </div>
      )}
    </div>
  )
}
