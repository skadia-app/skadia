// "Was passiert": the plan of a change — downloads, space, database growth,
// duration and the steps per area — with the free-space verdict and the
// override ("Trotzdem starten") when the plan does not fit.
import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { AlertTriangle } from 'lucide-react'
import type { GeoPlan, GeoPlanSource } from '@/api/geodata'
import { geodataApiErrorCode } from '@/api/geodata'
import {
  formatApproxDuration,
  formatBytes,
  formatDate,
  formatKnownBytes,
  geodataApiErrorText,
  offlinePlanText,
  planStepLabel,
  planWarningText,
  regionName,
  volumeList,
} from './geodataLabels'

export interface PlanSummary {
  downloadBytes: number
  persistentBytes: number | null
  transientBytes: number
  databaseBytes: number
  freeBytes: number
  /** Space that removal steps give back. */
  freedBytes: number
  seconds: number | null
  /** At least one figure rests on start values instead of measured ones. */
  rough: boolean
  /** At least one step runs only when the update brings new data. */
  conditional: boolean
  stepCount: number
}

/** Totals shown in the summary line of a plan. */
export function summarizePlan(plan: GeoPlan): PlanSummary {
  let persistent: number | null = 0
  let transient = 0
  let freed = 0
  let seconds = 0
  let hasSeconds = false
  let rough = false
  let conditional = false
  let stepCount = 0
  for (const area of plan.areas) {
    if (area.steps.length === 0) continue
    // The area estimate is the figure the time limit and the long-run
    // warning use; the step figures alone can be far lower.
    if (Number.isFinite(area.seconds)) {
      seconds += area.seconds
      hasSeconds = true
    }
    if (area.basis !== 'measured') rough = true
    for (const step of area.steps) {
      stepCount++
      let stepTransient = 0
      for (const v of step.volumes ?? []) {
        if (v.persistent_unknown) persistent = null
        else if (persistent !== null) persistent += v.persistent
        stepTransient += v.transient
      }
      transient = Math.max(transient, stepTransient)
      freed += step.freed_bytes ?? 0
      if (step.conditional) conditional = true
    }
  }
  return {
    downloadBytes: plan.totals.download_bytes,
    persistentBytes: persistent,
    transientBytes: transient,
    databaseBytes: plan.totals.database_bytes,
    freeBytes: plan.totals.filesystems.reduce((sum, fs) => sum + fs.free_bytes, 0),
    freedBytes: freed,
    seconds: hasSeconds ? seconds : null,
    rough,
    conditional,
    stepCount,
  }
}

/** Whether the plan carries offline map work for the area. */
export function planHasOffline(plan: GeoPlan | undefined, areaId: string): boolean {
  return plan?.areas.some(a => a.id === areaId && a.offline != null) ?? false
}

interface PlanPreviewProps {
  plan: GeoPlan | undefined
  loading?: boolean
  /** The plan request failed: a rejected change names its reason. */
  error?: unknown
  /** Text of a rejected change; defaults to the geodata API error text. */
  errorText?: (err: unknown) => string
  /** Label of an area id (existing area or catalogue region). */
  areaLabel: (id: string) => string
  /** Name of a source of a planned area; defaults to the catalogue name by id. */
  sourceName?: (source: GeoPlanSource) => string
  /** Set together with `onIgnoreDiskChange` to offer "Trotzdem starten" when the plan does not fit. */
  ignoreDisk?: boolean
  onIgnoreDiskChange?: (value: boolean) => void
}

export default function PlanPreview({
  plan,
  loading,
  error,
  errorText = geodataApiErrorText,
  areaLabel,
  sourceName = src => regionName({ id: src.id, label: src.label }),
  ignoreDisk,
  onIgnoreDiskChange,
}: PlanPreviewProps) {
  const { t, i18n } = useTranslation()
  const overrideId = useId()

  if (error) {
    return (
      <p role="alert" className="text-xs text-red-600 dark:text-red-400">
        {geodataApiErrorCode(error)
          ? t('geodata.plan.rejected', { reason: errorText(error) })
          : t('geodata.plan.loadError')}
      </p>
    )
  }
  if (!plan) {
    return (
      <p className="text-xs text-neutral-500 dark:text-neutral-400">
        {loading ? t('geodata.plan.loading') : t('geodata.plan.nothing')}
      </p>
    )
  }

  const s = summarizePlan(plan)
  const missing = plan.totals.filesystems.filter(fs => !fs.ok)
  const parts: string[] = []
  if (s.downloadBytes > 0) parts.push(t('geodata.plan.download', { size: formatBytes(s.downloadBytes) }))
  if (s.persistentBytes === null) parts.push(t('geodata.plan.diskUnknown'))
  else if (s.persistentBytes > 0) parts.push(t('geodata.plan.diskGrowth', { size: formatBytes(s.persistentBytes) }))
  else if (s.persistentBytes < 0) parts.push(t('geodata.plan.diskSavings', { size: formatBytes(-s.persistentBytes) }))
  if (s.transientBytes > 0) parts.push(t('geodata.plan.diskTemporary', { size: formatBytes(s.transientBytes) }))
  if (s.databaseBytes > 0) parts.push(t('geodata.plan.database', { size: formatBytes(s.databaseBytes) }))
  if (s.freedBytes > 0) parts.push(t('geodata.plan.freed', { size: formatBytes(s.freedBytes) }))
  if (plan.totals.filesystems.length > 0) parts.push(t('geodata.plan.free', { size: formatKnownBytes(s.freeBytes) }))
  if (s.seconds != null) parts.push(t('geodata.plan.duration', { duration: formatApproxDuration(s.seconds) }))

  // An area with only offline map work has no steps; it still has a line.
  const shownAreas = plan.areas.filter(a => a.steps.length > 0 || a.offline != null)
  const hasOffline = plan.areas.some(a => a.offline != null)
  const multipleAreas = shownAreas.length > 1
  const listFormat = new Intl.ListFormat(i18n.language || 'de', { style: 'long', type: 'conjunction' })
  const sourceText = (src: GeoPlanSource, fetch: boolean) => {
    const details: string[] = []
    if (src.state === 'present') {
      details.push(
        src.source_timestamp
          ? t('geodata.plan.sourceDate', { date: formatDate(src.source_timestamp) })
          : t('geodata.plan.sourcePresent'),
      )
    }
    if (src.fetch === 'download' || (!src.fetch && fetch && src.state !== 'present')) {
      details.push(
        (src.download_bytes ?? 0) > 0
          ? t('geodata.plan.sourceDownload', { size: formatBytes(src.download_bytes) })
          : t('geodata.plan.sourceDownloadUnknown'),
      )
    } else if (src.fetch === 'patch') {
      details.push(t('geodata.plan.sourcePatch'))
    } else if (src.state !== 'present') {
      details.push(t('geodata.plan.sourceUnused'))
    } else if (!fetch || src.download_bytes === 0) {
      details.push(t('geodata.plan.sourceKept'))
    }
    return t('geodata.plan.sourceItem', { name: sourceName(src), detail: details.join(' · ') })
  }

  return (
    <div className="space-y-2 text-sm" aria-busy={loading || undefined}>
      {s.stepCount === 0 && !hasOffline ? (
        <p className="text-neutral-600 dark:text-neutral-300">{t('geodata.plan.noWork')}</p>
      ) : (
        <>
          <p className="text-neutral-800 dark:text-neutral-200">{parts.join(' · ')}</p>
          {s.stepCount > 0 && (
            <p className="text-xs text-neutral-500 dark:text-neutral-400">
              {s.rough ? t('geodata.plan.basisDefault') : t('geodata.plan.basisMeasured')}
              {s.conditional && ` ${t('geodata.plan.conditionalNote')}`}
            </p>
          )}
          {shownAreas.map(area => (
            <div key={area.id}>
              {multipleAreas && (
                <p className="text-xs font-medium text-neutral-600 dark:text-neutral-300">{areaLabel(area.id)}</p>
              )}
              {area.steps.length > 0 && (
                <ol className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-neutral-600 dark:text-neutral-300">
                  {area.steps.map((step, i) => (
                    <li key={`${step.step}-${i}`}>
                      <span className="font-medium tabular-nums text-neutral-400 dark:text-neutral-500">{i + 1}</span>{' '}
                      {planStepLabel(step.step, step.cells)}
                      {step.conditional && (
                        <span className="text-neutral-400 dark:text-neutral-500"> {t('geodata.plan.conditional')}</span>
                      )}
                    </li>
                  ))}
                </ol>
              )}
              {!!area.sources?.length && !area.steps.some(step => step.step === 'source_remove') && (
                <p className="mt-1 text-xs text-neutral-600 dark:text-neutral-300">
                  {t('geodata.plan.sources', {
                    sources: listFormat.format(
                      area.sources.map(src =>
                        sourceText(
                          src,
                          area.steps.some(step => step.step === 'source_fetch'),
                        ),
                      ),
                    ),
                  })}
                </p>
              )}
              {area.offline && (
                <div className="mt-1 text-xs text-neutral-600 dark:text-neutral-300">
                  <p>{offlinePlanText(area.offline)}</p>
                  {area.offline.max_zoom > 0 && <p>{t('geodata.plan.offlineSeparate')}</p>}
                </div>
              )}
            </div>
          ))}
        </>
      )}

      {missing.map(fs => (
        <p
          key={fs.volumes.join(',')}
          role="alert"
          className="flex items-start gap-1.5 text-xs text-red-700 dark:text-red-400"
        >
          <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
          {(fs.missing_bytes ?? 0) > 0
            ? t('geodata.plan.notEnoughSpace', {
                volumes: volumeList(fs.volumes),
                missing: formatBytes(fs.missing_bytes),
                free: formatKnownBytes(fs.free_bytes),
              })
            : t('geodata.plan.notEnoughSpaceNoAmount', {
                volumes: volumeList(fs.volumes),
                free: formatKnownBytes(fs.free_bytes),
              })}
        </p>
      ))}

      {plan.warnings.map((w, i) => (
        <p key={`${w.code}-${i}`} className="flex items-start gap-1.5 text-xs text-amber-700 dark:text-amber-400">
          <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
          {planWarningText(w, areaLabel)}
        </p>
      ))}

      {!plan.ok && onIgnoreDiskChange && (
        <div className="flex items-start gap-2 pt-1">
          <input
            id={overrideId}
            type="checkbox"
            className="mt-0.5 accent-accent-DEFAULT"
            checked={ignoreDisk ?? false}
            onChange={e => onIgnoreDiskChange(e.target.checked)}
          />
          <label htmlFor={overrideId} className="text-xs text-neutral-700 dark:text-neutral-300">
            {t('geodata.plan.ignoreDisk')}
            <span className="block text-neutral-500 dark:text-neutral-400">{t('geodata.plan.ignoreDiskHint')}</span>
          </label>
        </div>
      )}
    </div>
  )
}
