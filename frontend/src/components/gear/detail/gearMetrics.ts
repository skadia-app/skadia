import { formatUsageMetric, type IntervalMetric } from '@/lib/gearUsageMetrics'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import {
  distanceFromDisplayValue,
  distanceInputUnit,
  distanceToDisplayValue,
  elevationFromDisplayValue,
  elevationInputUnit,
  elevationToDisplayValue,
  type UnitSystem,
} from '@/lib/units'
import type { TFunction } from 'i18next'

type ServiceMetricKey = IntervalMetric | 'elapsed_time_s'

export function formatGearUsageMetricValue(
  metric: string,
  value: number | null | undefined,
  unitFormatters: UnitFormatters,
): string {
  if (value == null || Number.isNaN(value)) return '\u2014'
  switch (metric) {
    case 'distance_m':
      return unitFormatters.formatDistance(value)
    case 'elevation_gain_m':
    case 'elevation_loss_m':
    case 'net_ascent_m':
    case 'net_descent_m':
    case 'lift_ascent_m':
    case 'lift_descent_m':
      return unitFormatters.formatElevation(value)
    default:
      return formatUsageMetric(metric, value, unitFormatters)
  }
}

export function gearMetricInputUnit(metric: ServiceMetricKey, units: UnitSystem, t: TFunction): string {
  switch (metric) {
    case 'distance_m':
      return distanceInputUnit(units)
    case 'moving_time_s':
    case 'elapsed_time_s':
      return 'h'
    case 'activity_count':
      return t('gearPages.service.units.count')
    case 'elapsed_days':
      return t('gearPages.service.units.days')
    case 'elevation_gain_m':
    case 'elevation_loss_m':
      return elevationInputUnit(units)
  }
}

export function gearMetricInputPlaceholder(metric: ServiceMetricKey, units: UnitSystem): string {
  switch (metric) {
    case 'distance_m':
      return units === 'imperial' ? '300' : '500'
    case 'moving_time_s':
    case 'elapsed_time_s':
      return '50'
    case 'activity_count':
      return '20'
    case 'elapsed_days':
      return '90'
    case 'elevation_gain_m':
    case 'elevation_loss_m':
      return units === 'imperial' ? '16000' : '5000'
  }
}

export function serviceMetricInputStep(metric: ServiceMetricKey): string {
  switch (metric) {
    case 'activity_count':
    case 'elapsed_days':
    case 'elevation_gain_m':
    case 'elevation_loss_m':
      return '1'
    default:
      return '0.1'
  }
}

export function gearMetricInputToBase(metric: ServiceMetricKey, value: string, units: UnitSystem): number {
  const parsed = parseFloat(value)
  if (!Number.isFinite(parsed) || parsed <= 0) return 0
  if (metric === 'distance_m') return distanceFromDisplayValue(parsed, units)
  if (metric === 'moving_time_s' || metric === 'elapsed_time_s') return parsed * 3600
  if (metric === 'elevation_gain_m' || metric === 'elevation_loss_m') return elevationFromDisplayValue(parsed, units)
  return parsed
}

export function gearMetricBaseToInputValue(metric: ServiceMetricKey, value: number, units: UnitSystem): number {
  if (metric === 'distance_m') return distanceToDisplayValue(value, units)
  if (metric === 'moving_time_s' || metric === 'elapsed_time_s') return value / 3600
  if (metric === 'elevation_gain_m' || metric === 'elevation_loss_m') return elevationToDisplayValue(value, units)
  return value
}
