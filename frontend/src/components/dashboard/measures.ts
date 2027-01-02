import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { activeLocale, fmtDuration, fmtNumber } from '@/lib/format'
import { distanceToDisplayValue, elevationToDisplayValue } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

/** What training, recent activities and the year can show. */
export const MEASURES = ['time', 'distance', 'ascent', 'descent'] as const
export type Measure = (typeof MEASURES)[number]

/** The sums of a week, a day or a year. Zero stands for no value. */
export interface Sums extends Record<Measure, number> {
  deducted: Partial<Record<Measure, boolean>>
}

const STORAGE_KEY = 'skadia-dashboard-measure'

function stored(): Measure {
  try {
    const value = localStorage.getItem(STORAGE_KEY)
    return MEASURES.find(measure => measure === value) ?? 'time'
  } catch {
    return 'time'
  }
}

/** The chosen measure, remembered in this browser. */
export function useMeasure() {
  const [measure, setMeasure] = useState(stored)
  return {
    measure,
    setMeasure: (next: Measure) => {
      setMeasure(next)
      try {
        localStorage.setItem(STORAGE_KEY, next)
      } catch {
        // Without storage the choice holds until the page is left.
      }
    },
  }
}

/** Writes values of any measure. */
export function useMeasureText() {
  const { t } = useTranslation()
  const { options, formatDistanceCompact, formatElevation } = useUnitFormatters()

  const value = (measure: Measure, value: number) => {
    if (measure === 'time') return fmtDuration(value, 'hours')
    return measure === 'distance' ? formatDistanceCompact(value) : formatElevation(value)
  }

  return {
    label: (measure: Measure, deducted?: boolean) =>
      deducted
        ? t('dashboardPage.withoutLiftsLabel', { label: t(`dashboardPage.measures.${measure}`) })
        : t(`dashboardPage.measures.${measure}`),
    /** With its unit. */
    value,
    /** With its unit, and with a note if lift rides are left out. */
    noted: (measure: Measure, sums: Sums) =>
      `${value(measure, sums[measure])}${sums.deducted[measure] ? ` ${t('dashboardPage.withoutLifts')}` : ''}`,
    /** Of a whole year, without what does not matter there. */
    total: (measure: Measure, value: number) => {
      if (measure === 'time') return `${fmtNumber(Math.round(value / 3600))} h`
      return measure === 'distance' ? formatDistanceCompact(value, 0) : formatElevation(value)
    },
    /** Without its unit, for a bar. */
    short: (measure: Measure, value: number) => {
      if (measure === 'time') return fmtDuration(value, 'hours').replace(/ h$/, '')
      if (measure === 'distance') {
        return fmtNumber(distanceToDisplayValue(value, options.units), { maximumFractionDigits: 1 }, activeLocale())
      }
      return fmtNumber(Math.round(elevationToDisplayValue(value, options.units)))
    },
  }
}
