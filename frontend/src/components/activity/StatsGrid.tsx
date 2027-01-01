import type { TFunction } from 'i18next'
import type { TotalOrigins } from '@/lib/valueCheckOrigins'
import { useMemo, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { Activity, StreamPoint } from '@/api/types'
import type { ValueCheck, ValueMetricName } from '@/api/valueCheck'
import { hasValueTileMarker, ValueTileMarker } from '@/components/activity/ValueTileMarker'
import { fmtDuration, fmtNumber, fmtPower } from '@/lib/format'
import { formatDuration } from '@/lib/utils'
import { fieldLabel, fieldUnit, formatSpeedValue, cyclesLabel, defaultSpeedMode } from '@/lib/sportFieldLabels'
import { getSegmentGroup } from '@/lib/sportTaxonomy'
import { getNetActivityTotals, getNetAverageSpeedMs } from '@/lib/netActivityTotals'
import { isPedalled, meanPedallingPower } from '@/lib/pedallingPower'
import { normalizedPower, trainingStressScore } from '@/lib/trainingValues'
import { localeForLanguage } from '@/i18n/languages'
import { useUser } from '@/providers/UserProvider'
import {
  formatDistance,
  formatElevation,
  formatShortLength,
  formatTemperature,
  type UnitFormatOptions,
} from '@/lib/units'

interface StatsGridProps {
  activity: Activity
  /** The recording, once loaded: provides the average power while pedalling. */
  streams?: StreamPoint[]
  origins?: TotalOrigins
  variant?: 'default' | 'overview'
  /** From useActivityValueCheck: marks values from another source than the imported one, and open findings. */
  valueCheck?: ValueCheck | null
  /** Opens the value corrections dialog at a metric; the markers are plain images without it. */
  onOpenValueReview?: (metric: ValueMetricName) => void
}

interface StatItem {
  label: string
  value: ReactNode
  /** Smaller secondary value shown below the primary (e.g. speed below pace) */
  secondary?: string
  origin?: string
  lift?: boolean
  /** The value is the previous one until the new one that is due is there. */
  pending?: boolean
  /** Value check marker next to the label. */
  marker?: ReactNode
  /** Value check metric the label opens in the corrections dialog. */
  metric?: ValueMetricName
  title?: string
}

const TSS_METHOD_INFO: Record<string, { icon: string; labelKey: string }> = {
  power_np: { icon: '⚡', labelKey: 'activityStats.tssMethods.powerNp' },
  power_avg: { icon: '⚡', labelKey: 'activityStats.tssMethods.powerAvg' },
  hr_stream: { icon: '♥', labelKey: 'activityStats.tssMethods.hrStream' },
  hr_avg: { icon: '♥', labelKey: 'activityStats.tssMethods.hrAvg' },
  pace_ngp: { icon: '🏃', labelKey: 'activityStats.tssMethods.paceNgp' },
  pace_swim: { icon: '🏊', labelKey: 'activityStats.tssMethods.paceSwim' },
  multi: { icon: '🔀', labelKey: 'activityStats.tssMethods.multi' },
}

const STRENGTH_SPORT_TYPES = ['fitness_equipment', 'training', 'strength_training']

function formatSignedElevation(
  meters: number | null | undefined,
  sign: '+' | '−',
  options: UnitFormatOptions,
): string | null {
  if (meters == null || isNaN(meters) || meters <= 0) return null
  return `${sign}${formatElevation(meters, options)}`
}

function totalStats(
  { activity, origins, valueCheck, onOpenValueReview }: StatsGridProps,
  t: TFunction,
  unitOptions: UnitFormatOptions,
): (StatItem | null)[] {
  const net = getNetActivityTotals(activity)
  const gain = formatSignedElevation(net.elevationGainM, '+', unitOptions)
  const loss = formatSignedElevation(net.elevationLossM, '−', unitOptions)

  // Value check marker of a metric: an open finding or running change, or the
  // source of a value that does not come from the imported file. The reasons
  // and actions are in the value corrections dialog.
  const valueMarker = (metric: ValueMetricName): ReactNode => {
    const state = valueCheck?.[metric]
    return state && hasValueTileMarker(metric, state) ? (
      <ValueTileMarker reviewOnly={!!origins} metric={metric} state={state} onOpen={onOpenValueReview} />
    ) : undefined
  }

  const elevationMarker = valueMarker('elevation')
  const ascent = gain ?? (loss == null && elevationMarker ? `+${formatElevation(0, unitOptions)}` : null)

  const deducted = (raw: number | null, value: number) => !!origins && raw != null && value < raw
  return [
    {
      label: t('activityStats.distance'),
      value: formatDistance(net.distanceM, unitOptions),
      origin: origins?.distance,
      lift: deducted(activity.distance_m, net.distanceM),
      marker: valueMarker('distance'),
      metric: 'distance',
    },
    {
      label: t('activityStats.duration'),
      value: formatDuration(activity.elapsed_time_s ?? 0),
      title: t('activityStats.durationHint'),
    },
    activity.timer_time_s != null
      ? { label: t('activityStats.deviceTimer'), value: fmtDuration(activity.timer_time_s, 'short') }
      : null,
    {
      label: t('activityStats.movingTime'),
      value: activity.moving_time_s != null ? formatDuration(activity.moving_time_s) : null,
      origin: origins?.moving_time,
      marker: valueMarker('moving_time'),
      metric: 'moving_time',
    },
    // One elevation marker: at the ascent, or at the descent when the ascent
    // tile is hidden (no net ascent), so it is shown and announced once. With
    // neither tile to show, a zero ascent stays visible as long as the marker
    // has something to say.
    {
      label: t('activityStats.ascent'),
      value: ascent,
      origin: origins?.elevation,
      lift: deducted(activity.elevation_gain_m, net.elevationGainM),
      marker: ascent ? elevationMarker : undefined,
      metric: 'elevation',
    },
    {
      label: t('activityStats.descent'),
      value: loss,
      origin: origins?.descent,
      lift: deducted(activity.elevation_loss_m, net.elevationLossM),
      marker: ascent ? undefined : elevationMarker,
      metric: !ascent && origins ? 'elevation' : undefined,
    },
  ]
}

export function StatsGrid({
  activity,
  streams,
  variant = 'default',
  origins,
  valueCheck,
  onOpenValueReview,
}: StatsGridProps) {
  const { t } = useTranslation()
  const { locale, units } = useUser()
  const unitOptions = { locale: localeForLanguage(locale), units }
  const sport = activity.sport_type
  const npValue = normalizedPower(activity)
  // Shown only next to an average that is lower because it counts coasting.
  const pedallingPower = useMemo(
    () => (streams && isPedalled(sport, activity.sub_type) ? meanPedallingPower(streams) : null),
    [streams, sport, activity.sub_type],
  )
  const showPedallingPower =
    pedallingPower != null &&
    activity.avg_power_w != null &&
    Math.round(pedallingPower) > Math.round(activity.avg_power_w)

  const avgSpeedMs = getNetAverageSpeedMs(activity)
  const avgWithoutLift = !!origins && avgSpeedMs !== activity.avg_speed_ms

  const stats: (StatItem | null)[] = [
    ...totalStats({ activity, origins, valueCheck, onOpenValueReview }, t, unitOptions),

    // Pace-native sports show pace primary plus speed secondary.
    avgSpeedMs != null
      ? defaultSpeedMode(sport) === 'pace'
        ? {
            label: t('activityStats.avgPace'),
            value: formatSpeedValue(avgSpeedMs, sport, 'pace', unitOptions),
            secondary: formatSpeedValue(avgSpeedMs, sport, 'speed', unitOptions),
            lift: avgWithoutLift,
          }
        : {
            label: t('activityStats.avgSpeed'),
            value: formatSpeedValue(avgSpeedMs, sport, 'speed', unitOptions),
            lift: avgWithoutLift,
          }
      : null,

    // Best pace / max speed uses the same primary/secondary pattern.
    activity.max_speed_ms != null
      ? defaultSpeedMode(sport) === 'pace'
        ? {
            label: t('activityStats.bestPace'),
            value: formatSpeedValue(activity.max_speed_ms, sport, 'pace', unitOptions),
            secondary: formatSpeedValue(activity.max_speed_ms, sport, 'speed', unitOptions),
          }
        : {
            label: t('activityStats.maxSpeed'),
            value: formatSpeedValue(activity.max_speed_ms, sport, 'speed', unitOptions),
          }
      : null,

    activity.avg_heart_rate != null
      ? {
          label: t('activityStats.avgHeartRate'),
          value: `${Math.round(activity.avg_heart_rate)} bpm`,
        }
      : null,
    activity.max_heart_rate != null
      ? {
          label: t('activityStats.maxHeartRate'),
          value: `${activity.max_heart_rate} bpm`,
        }
      : null,
    activity.min_heart_rate != null
      ? {
          label: t('activityStats.minHeartRate'),
          value: `${activity.min_heart_rate} bpm`,
        }
      : null,

    // Sport-specific field labels are still provided by the domain label layer.
    activity.avg_power_w != null
      ? {
          label: `Ø ${fieldLabel('power', sport)}`,
          value: fmtPower(activity.avg_power_w),
          secondary: showPedallingPower
            ? t('activityStats.powerWhilePedalling', { power: fmtPower(pedallingPower) })
            : undefined,
        }
      : null,
    activity.max_power_w != null
      ? {
          label: `Max. ${fieldLabel('power', sport)}`,
          value: fmtPower(activity.max_power_w),
        }
      : null,
    npValue != null
      ? {
          label: 'NP',
          value: fmtPower(npValue),
          title: t('activityStats.normalizedPower'),
          pending: activity.load_recompute_pending,
        }
      : null,

    activity.avg_cadence != null
      ? {
          label: `Ø ${fieldLabel('cadence', sport)}`,
          value: `${Math.round(activity.avg_cadence)} ${fieldUnit('cadence', sport)}`,
          title: fieldLabel('cadence', sport),
        }
      : null,

    activity.avg_temperature_c != null
      ? {
          label: t('activityStats.avgTemperature'),
          value: formatTemperature(activity.avg_temperature_c, unitOptions),
        }
      : null,
    activity.min_temperature_c != null &&
    activity.max_temperature_c != null &&
    activity.min_temperature_c !== activity.max_temperature_c
      ? {
          label: t('activityStats.temperatureMinMax'),
          value: `${formatTemperature(activity.min_temperature_c, unitOptions)} – ${formatTemperature(activity.max_temperature_c, unitOptions)}`,
        }
      : null,

    // TSS
    (() => {
      const tssValue = trainingStressScore(activity)
      if (tssValue == null) return null
      const method = activity.tss_method ? TSS_METHOD_INFO[activity.tss_method] : undefined
      const isStrength = STRENGTH_SPORT_TYPES.includes(sport)
      const isHrBased = method?.icon === '♥'
      const methodSuffix = method ? ` ${method.icon}` : ''
      const baseTitle = method ? t(method.labelKey) : 'Training Stress Score'
      const warningNote = isStrength && isHrBased ? ` ${t('activityStats.strengthHrTssWarning')}` : ''
      return {
        label: `TSS${methodSuffix}`,
        value: `${Math.round(tssValue)}`,
        title: baseTitle + warningNote,
        pending: activity.load_recompute_pending,
      }
    })(),

    // TRIMP
    activity.trimp != null && activity.trimp > 0
      ? {
          label: 'TRIMP',
          value: `${Math.round(activity.trimp)}`,
          title: t('activityStats.trimpTitle'),
          pending: activity.load_recompute_pending,
        }
      : null,

    activity.total_calories != null
      ? {
          label: t('activityStats.calories'),
          value: `${fmtNumber(activity.total_calories, 0)} kcal`,
        }
      : null,

    activity.total_work_j != null
      ? {
          label: t('activityStats.work'),
          value: `${fmtNumber(activity.total_work_j / 1000, 1)} kJ`,
        }
      : null,

    // Total cycles use sport-specific labels from the domain label layer.
    activity.total_cycles != null && cyclesLabel(sport) != null
      ? {
          label: cyclesLabel(sport)!,
          value: `${fmtNumber(activity.total_cycles, {}, unitOptions.locale)}`,
        }
      : null,

    // IF (Intensity Factor)
    activity.intensity_factor != null
      ? {
          label: 'IF',
          value: fmtNumber(activity.intensity_factor, 2),
          title: t('activityStats.intensityFactor'),
        }
      : null,

    // Balance L/R
    activity.left_right_balance != null
      ? {
          label: 'Balance L/R',
          value: `${fmtNumber(activity.left_right_balance, 1)} / ${fmtNumber(100 - activity.left_right_balance, 1)} %`,
        }
      : null,

    activity.training_load_peak != null
      ? {
          label: t('activityStats.trainingLoad'),
          value: `${Math.round(activity.training_load_peak)}`,
        }
      : null,

    activity.aerobic_training_effect != null || activity.anaerobic_training_effect != null
      ? {
          label: t('activityStats.trainingEffect'),
          value: (
            <div className="flex flex-wrap gap-x-3 gap-y-1">
              {activity.aerobic_training_effect != null && (
                <TrainingEffect
                  value={activity.aerobic_training_effect}
                  label={t('activityStats.aerobicTrainingEffect')}
                  description={t('activityDetail.titles.trainingEffect')}
                />
              )}
              {activity.anaerobic_training_effect != null && (
                <TrainingEffect
                  value={activity.anaerobic_training_effect}
                  label={t('activityStats.anaerobicTrainingEffect')}
                  description={t('activityStats.anaerobicTrainingEffectTitle')}
                />
              )}
            </div>
          ),
        }
      : null,

    // Ø SpO2
    activity.avg_spo2_pct != null
      ? {
          label: 'Ø SpO2',
          value: `${fmtNumber(activity.avg_spo2_pct, 1)} %`,
          title: t('activityStats.avgSpo2Title'),
        }
      : null,

    activity.is_electric && activity.avg_lev_motor_power_w != null
      ? {
          label: t('activityStats.avgMotorPower'),
          value: fmtPower(activity.avg_lev_motor_power_w),
        }
      : null,
    activity.is_electric && activity.max_lev_motor_power_w != null
      ? {
          label: t('activityStats.maxMotorPower'),
          value: fmtPower(activity.max_lev_motor_power_w),
        }
      : null,
    activity.is_electric && activity.lev_battery_consumption_pct != null
      ? {
          label: t('activityStats.batteryConsumption'),
          value: `${fmtNumber(activity.lev_battery_consumption_pct, 1)} %`,
        }
      : null,

    activity.pool_length_m != null
      ? {
          label: t('activityStats.poolLength'),
          value: formatElevation(activity.pool_length_m, unitOptions),
        }
      : null,
    activity.num_lengths != null
      ? {
          label: t('activityStats.lengths'),
          value: `${activity.num_lengths}`,
        }
      : null,
    activity.num_active_lengths != null &&
    activity.num_lengths != null &&
    activity.num_active_lengths !== activity.num_lengths
      ? {
          label: t('activityStats.activeLengths'),
          value: `${activity.num_active_lengths}`,
        }
      : null,
    activity.avg_stroke_count != null
      ? {
          label: t('activityStats.avgStrokesPerLength'),
          value: `${fmtNumber(activity.avg_stroke_count, 1)}`,
        }
      : null,
    activity.avg_stroke_distance_m != null
      ? {
          label:
            getSegmentGroup(sport) === 'swim'
              ? t('activityStats.avgDistancePerStroke')
              : t('activityStats.avgDistancePerStrike'),
          value: formatShortLength(activity.avg_stroke_distance_m, unitOptions),
        }
      : null,
  ]

  const visible = (stats.filter(Boolean) as StatItem[]).filter(s => s.value && s.value !== '—')

  if (visible.length === 0) return null

  return (
    <div
      className={
        variant === 'overview'
          ? 'grid grid-cols-2 xl:grid-cols-4 gap-3'
          : 'grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-6 gap-4'
      }
    >
      {visible.map(({ label, value, secondary, marker, metric, title, origin, lift, pending }) => (
        <div
          key={label}
          className="min-w-0 wrap-anywhere rounded-lg border border-neutral-200 dark:border-neutral-800 p-3"
        >
          <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1 flex items-center gap-1.5">
            {metric && onOpenValueReview && valueCheck?.[metric] ? (
              <button
                type="button"
                aria-label={t('valueCheck.tile.openLabel', { metric: label })}
                aria-haspopup="dialog"
                className="-mx-1 cursor-pointer rounded px-1 text-left underline-offset-2 transition-colors hover:text-neutral-800 hover:underline hover:decoration-dotted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:hover:text-neutral-200"
                onClick={() => onOpenValueReview(metric)}
              >
                {label}
              </button>
            ) : (
              <span title={title}>{label}</span>
            )}
            {marker}
          </div>
          <div className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 tabular-nums">{value}</div>
          {origin && <p className="mt-1 text-xs text-neutral-600 dark:text-neutral-300">{origin}</p>}
          {lift && (
            <p className="mt-1 text-xs text-neutral-600 dark:text-neutral-300">
              {t('activityDetail.overview.withoutLift')}
            </p>
          )}
          {pending && (
            <p className="mt-1 text-xs text-neutral-600 dark:text-neutral-300">{t('activityStats.recomputePending')}</p>
          )}
          {secondary && (
            <div className="text-xs text-neutral-400 dark:text-neutral-500 tabular-nums mt-0.5">{secondary}</div>
          )}
        </div>
      ))}
    </div>
  )
}

function TrainingEffect({ value, label, description }: { value: number; label: string; description: string }) {
  return (
    <details className="min-w-0">
      <summary
        title={description}
        className="cursor-help list-none rounded focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
      >
        {fmtNumber(value, 1)}
        <span className="block text-xs font-normal text-neutral-500 underline decoration-dotted underline-offset-2 dark:text-neutral-400">
          {label}
        </span>
      </summary>
      <p className="mt-1 text-xs font-normal">{description}</p>
    </details>
  )
}
