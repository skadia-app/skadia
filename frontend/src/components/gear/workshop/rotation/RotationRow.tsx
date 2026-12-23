import { AlertTriangle, Check, Repeat2, Ruler } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatPercent } from '@/lib/units'
import type { ComponentType } from '@/lib/generatedGearSchema'
import { formatWorkshopReading } from '../format'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { PartIcon } from '../PartIcon'
import { secondaryClass, inlineLinkClass } from '../controls'
import { partDate } from '../dates'
import type { RotationMeasureOptions } from './types'
import type { RotationMetric } from '@/lib/gearUsageMetrics'
import type { RotationMemberView, WorkshopRow } from '@/api/workshop'
import { brandModelName } from '../identityCodes'
import { PartNumber } from '../PartNumber'

const states = new Set([
  'mountedHere',
  'mountedElsewhere',
  'attachedToAssembly',
  'neverMounted',
  'unknownInstallation',
  'retired',
  'consumed',
  'stored',
  'new',
  'active',
  'unknown',
])
const reasons = new Set([
  'incompatibleSpeed',
  'invalidSpeed',
  'positionUnavailable',
  'gearRetired',
  'ineligibleType',
  'incompatiblePreset',
  'incompatibleScope',
  'incompatibleType',
  'incompatibleBehavior',
  'incompatibleTemplate',
  'excludedSlot',
  'invalidParent',
  'unknown',
])
/** What is still open about a reserve; a wear warning stands beside its measurement. */
const reservations = ['unknownSpeed', 'unresolvedCompatibility'] as const

export function RotationRow({
  row,
  part,
  name,
  label,
  serial,
  types,
  active,
  replace,
  holder,
  misfit,
  metric,
  lifetimeMetric,
  hasInterval,
  zone,
  onPart,
  onMeasure,
  onSwap,
}: {
  row: RotationMemberView
  part?: WorkshopRow
  /** Full name with serial for accessible labels. */
  name: string
  label: string
  serial?: number
  types: ReadonlyMap<string, ComponentType>
  active: boolean
  replace: boolean
  /** Names what holds the part, for one that is mounted elsewhere. */
  holder: string
  /** Names both numbers of speeds of a part that does not fit the drive. */
  misfit?: string
  metric: RotationMetric
  lifetimeMetric: RotationMetric
  hasInterval: boolean
  zone: string
  onPart?: () => void
  onMeasure?: (options: RotationMeasureOptions) => void
  onSwap?: () => void
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const quantity = (metric: RotationMetric, value?: number) => formatUsageMetric(metric, value, units)
  const date = (value: string) => partDate(value, zone, units.options.locale)
  const state =
    row.state === 'mountedElsewhere' || row.state === 'attachedToAssembly'
      ? holder
      : t(`workshop.rotation.state.${states.has(row.state) ? row.state : 'unknown'}`)
  const manufacture = part ? (brandModelName(part) ?? '') : ''
  const latest = row.measurement?.latest
  const rotationDefaults =
    part?.definition?.defaults ?? part?.identity?.definition.defaults ?? types.get(part?.typeKey ?? '')?.workshop
  const measurementKey = row.measurementKey ?? row.measurement?.key ?? rotationDefaults?.rotationMeasurement
  const defaultMeasure = rotationDefaults?.measurements?.find(item => item.key === measurementKey)
  const warning = row.measurement?.warning ?? false
  const progress = row.progress
  const usage = row.installUsage?.[metric]
  const lifetime = row.lifetime[lifetimeMetric]
  const canMeasure = onMeasure && measurementKey
  const dates = row.startUnknown
    ? t('workshop.rotation.state.unknownInstallation')
    : row.installation &&
      (active
        ? t('workshop.rotation.since', { date: date(row.installation.start) })
        : row.installation.end
          ? t('workshop.rotation.lastStint', { start: date(row.installation.start), end: date(row.installation.end) })
          : t('workshop.rotation.lastStintUnknownEnd', { start: date(row.installation.start) }))
  const blocked = new Set(row.candidate.reasons?.filter(reason => reasons.has(reason)))
  const percent = progress ? Math.max(0, Math.min(1, progress.fraction)) : 0
  // Shown and read aloud alike: a value that is only a proven minimum says so in both.
  const progressText =
    progress &&
    t('workshop.rotation.progressValue', {
      value: formatWorkshopReading(
        metric,
        {
          value: progress.minimum,
          minimum: progress.minimum,
          certainty: progress.complete ? 'exact' : 'minimum',
        },
        units,
      ),
      limit: quantity(metric, progress.limit),
    })

  function measure() {
    if (!measurementKey) return
    onMeasure?.({
      key: measurementKey,
      unit: '%',
      direction: 'increasing',
      seriesId: row.measurement?.id,
      limit: row.measurement ? row.measurement.limit : defaultMeasure?.limit,
    })
  }

  return (
    <li className="grid min-w-0 grid-cols-[minmax(0,1.3fr)_minmax(0,1fr)] items-center gap-x-3 gap-y-2 py-3 lg:grid-cols-[minmax(8rem,1.2fr)_minmax(10rem,1.7fr)_minmax(5rem,.65fr)_minmax(7rem,.9fr)_minmax(6rem,.7fr)] lg:gap-4">
      <div className="col-start-1 row-start-1 flex min-w-0 items-center gap-2">
        <PartIcon
          typeKey={part?.typeKey}
          types={types}
          icon={rotationDefaults?.icon}
          size={28}
          illustrated
          className="shrink-0"
        />
        <div className="min-w-0 text-sm">
          {onPart ? (
            <button
              type="button"
              className={`wrap-anywhere text-start font-semibold ${inlineLinkClass}`}
              onClick={onPart}
            >
              {label}
              <PartNumber of={{ number: serial }} />
            </button>
          ) : (
            <strong className="wrap-anywhere">
              {label}
              <PartNumber of={{ number: serial }} />
            </strong>
          )}
          {manufacture && <p className="wrap-anywhere text-xs text-neutral-500 dark:text-neutral-400">{manufacture}</p>}
        </div>
      </div>
      <div className="col-span-2 row-start-2 min-w-0 space-y-1.5 lg:col-start-2 lg:col-span-1 lg:row-start-1">
        <div className="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-1 text-xs tabular-nums">
          <span className="text-neutral-600 dark:text-neutral-400">{dates || state}</span>
          {progress ? (
            <span className="font-medium">{progressText}</span>
          ) : (
            usage && <span className="font-medium">{formatWorkshopReading(metric, usage, units)}</span>
          )}
        </div>
        {hasInterval && (
          <div
            className="h-1.5 overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800"
            role={progress ? 'progressbar' : undefined}
            aria-label={progress ? t('workshop.rotation.progressFor', { name }) : undefined}
            aria-valuenow={progress ? percent * 100 : undefined}
            aria-valuetext={progressText}
          >
            <div
              className={`h-full rounded-full ${active ? (progress?.due ? 'bg-rose-600 dark:bg-rose-400' : 'bg-accent-DEFAULT') : 'bg-neutral-500 dark:bg-neutral-600'}`}
              style={{ width: `${percent * 100}%` }}
            />
          </div>
        )}
        {progress && !progress.complete && !progress.due && (
          <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.rotation.incomplete')}</p>
        )}
      </div>
      <div className="col-start-2 row-start-3 min-w-0 text-end text-xs tabular-nums lg:col-start-3 lg:row-start-1 lg:text-start">
        <p className="text-neutral-600 dark:text-neutral-400">{t('workshop.rotation.lifetime')}</p>
        <p className="font-semibold">{formatWorkshopReading(lifetimeMetric, lifetime, units)}</p>
      </div>
      <div className="col-start-1 row-start-3 min-w-0 text-xs tabular-nums lg:col-start-4 lg:row-start-1">
        {latest && (
          <div className="space-y-0.5">
            <p>
              {t('workshop.rotation.elongation')} <strong>{formatPercent(latest.value, units.options, 2)}</strong>
            </p>
            <time className="text-neutral-500 dark:text-neutral-400" dateTime={latest.at}>
              {date(latest.at)}
            </time>
            {row.measurement?.limit !== undefined && (
              <span className="ms-1.5 text-neutral-500 dark:text-neutral-400">
                {t('workshop.rotation.measurementLimit', {
                  value: formatPercent(row.measurement.limit, units.options, 2),
                })}
              </span>
            )}
            {warning && (
              <p className="flex items-start gap-1 font-medium text-rose-700 dark:text-rose-300">
                <AlertTriangle className="size-3.5 shrink-0" aria-hidden="true" />
                {t('workshop.rotation.wearWarning')}
              </p>
            )}
          </div>
        )}
        {canMeasure && (
          <button
            className={`mt-0.5 inline-flex items-center gap-1.5 text-start ${inlineLinkClass}`}
            type="button"
            aria-label={t('workshop.rotation.measureFor', { name })}
            onClick={measure}
          >
            <Ruler className="size-4 shrink-0" aria-hidden="true" />
            {t('workshop.rotation.measure')}
          </button>
        )}
      </div>
      <div className="col-start-2 row-start-1 justify-self-end text-end text-xs lg:col-start-5">
        {active ? (
          <span className="inline-flex items-center gap-1 rounded bg-emerald-50 px-1.5 py-0.5 font-medium text-emerald-800 dark:bg-emerald-950 dark:text-emerald-300">
            <Check className="size-3.5" aria-hidden="true" />
            {state}
          </span>
        ) : onSwap && row.candidate.selectable ? (
          <button
            type="button"
            className={secondaryClass}
            aria-label={t(replace ? 'workshop.rotation.replaceWith' : 'workshop.rotation.mountPart', { name })}
            onClick={onSwap}
          >
            <Repeat2 className="size-4 shrink-0" aria-hidden="true" />
            {t(replace ? 'workshop.rotation.replace' : 'workshop.rotation.mount')}
          </button>
        ) : (
          <span className="text-neutral-600 dark:text-neutral-400">{state}</span>
        )}
        {[...blocked].map(reason => (
          <p key={reason} className="mt-1 text-neutral-600 dark:text-neutral-400">
            {(reason === 'incompatibleSpeed' && misfit) || t(`workshop.rotation.reason.${reason}`)}
          </p>
        ))}
        {!active &&
          reservations
            .filter(code => row.candidate.confirmations?.includes(code))
            .map(code => (
              <p key={code} className="mt-1 text-amber-800 dark:text-amber-300">
                {t(`workshop.rotation.reservation.${code}`)}
              </p>
            ))}
      </div>
    </li>
  )
}
