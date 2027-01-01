import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { endOfWeek, getISOWeek, startOfWeek, subWeeks } from 'date-fns'
import { fetchActivities } from '@/api/activities'
import { fetchPMC, type PMCDataPoint } from '@/api/stats'
import { fetchHealthDailySummary, fetchHealthSleep, fetchHealthHRV } from '@/api/health'
import type { HealthDailySummary, HealthSleep } from '@/api/health'
import type { Activity } from '@/api/types'
import { sumActivities } from '@/lib/activityTotals'
import { hrvEntryByDay } from '@/lib/healthHrv'
import { useAccountToday } from '@/providers/UserProvider'
import { activitiesByDay, dateKey } from './calendarDates'
import { entriesByDay, type CalendarMaintenanceEntry } from './maintenanceEntries'

export type ViewTab = 'weeks' | 'year'
export type YearViewMode = 'calendar' | 'heatmap'
export const CALENDAR_WEEK_COUNT = 8
const NO_ACTIVITIES: Activity[] = []
const NO_LOAD: PMCDataPoint[] = []

// Weekly activity and load reads stay mounted when switching views, preserving their cache lifecycle.
export function useCalendarWeeks(
  anchorDate: Date,
  healthEnabled: boolean,
  maintenanceEntries: CalendarMaintenanceEntry[],
) {
  const weekCount = CALENDAR_WEEK_COUNT
  const today = useAccountToday()
  // Computed date range for the grid — 8 week view starting from anchorDate
  const { gridStart, gridEnd } = useMemo(() => {
    const end = endOfWeek(anchorDate, { weekStartsOn: 1 })
    const start = startOfWeek(subWeeks(anchorDate, weekCount - 1), { weekStartsOn: 1 })
    return { gridStart: start, gridEnd: end }
  }, [anchorDate])

  const fromStr = dateKey(gridStart)
  const toStr = dateKey(gridEnd)

  // ── Workshop maintenance (accounts with an active workshop only) ──────────
  const maintenanceByDate = useMemo(
    () => entriesByDay(maintenanceEntries, fromStr, toStr),
    [maintenanceEntries, fromStr, toStr],
  )

  // ── Fetch Activities ──────────────────────────────────────────────────────
  const { data: activitiesData } = useQuery({
    queryKey: ['calendar-activities', fromStr, toStr],
    queryFn: () =>
      fetchActivities(undefined, 500, 'started_at', 'desc', {
        dateFrom: fromStr,
        dateTo: toStr,
      }),
  })

  const activities = activitiesData?.activities ?? NO_ACTIVITIES

  // Group activities by date
  const activitiesByDate = useMemo(() => activitiesByDay(activities), [activities])

  // ── Fetch PMC data ────────────────────────────────────────────────────────
  const { data: pmcData } = useQuery({
    queryKey: ['calendar-pmc', fromStr, toStr],
    queryFn: () => fetchPMC(fromStr, toStr),
  })

  const pmcByDate = useMemo(() => {
    const map = new Map<string, PMCDataPoint>()
    if (pmcData) {
      for (const p of pmcData) {
        map.set(p.date, p)
      }
    }
    return map
  }, [pmcData])

  // ── Fetch Health Data ──────────────────────────────────────────────
  const { data: healthDailies } = useQuery({
    queryKey: ['health', 'daily', fromStr, toStr],
    queryFn: () => fetchHealthDailySummary(fromStr, toStr),
    enabled: healthEnabled,
  })

  const { data: healthSleepData } = useQuery({
    queryKey: ['health', 'sleep', fromStr, toStr],
    queryFn: () => fetchHealthSleep(fromStr, toStr),
    enabled: healthEnabled,
  })

  const { data: healthHRVData } = useQuery({
    queryKey: ['health', 'hrv', fromStr, toStr],
    queryFn: () => fetchHealthHRV(fromStr, toStr),
    enabled: healthEnabled,
  })

  const healthDailyByDate = useMemo(() => {
    const map = new Map<string, HealthDailySummary>()
    for (const d of healthDailies ?? []) map.set(d.calendar_date, d)
    return map
  }, [healthDailies])

  const healthSleepByDate = useMemo(() => {
    const map = new Map<string, HealthSleep>()
    for (const s of healthSleepData ?? []) map.set(s.calendar_date, s)
    return map
  }, [healthSleepData])

  const healthHRVByDate = useMemo(() => hrvEntryByDay(healthHRVData ?? []), [healthHRVData])

  // ── Build weeks array ─────────────────────────────────────────────────────
  const weeks = useMemo(() => {
    const result: Date[][] = []
    const current = new Date(gridStart)
    for (let w = 0; w < weekCount; w++) {
      const days: Date[] = []
      for (let d = 0; d < 7; d++) {
        days.push(new Date(current))
        current.setDate(current.getDate() + 1)
      }
      result.push(days)
    }
    return result
  }, [gridStart, weekCount])

  // ── Weekly summaries ──────────────────────────────────────────────────────
  const weekSummaries = useMemo(() => {
    return weeks.map(days => {
      const monday = days[0]
      const sunday = days[6]
      const weekNum = getISOWeek(monday)

      const totals = sumActivities(days.flatMap(day => activitiesByDate.get(dateKey(day)) ?? []))
      // The load of a day comes from the training load curve, which also counts
      // the parts of a multisport activity.
      const load = days.reduce((sum, day) => sum + (pmcByDate.get(dateKey(day))?.tss ?? 0), 0)

      // PMC values at the end of the week, in the current week those of today:
      // the curve goes on without training after it.
      const lastDay = days
        .map(dateKey)
        .filter(day => day <= today)
        .at(-1)
      const pmc = lastDay ? pmcByDate.get(lastDay) : undefined

      return {
        weekNum,
        monday,
        sunday,
        totalTSS: Math.round(load),
        totalDistance: totals.distanceM,
        totalTime: totals.durationS,
        actCount: totals.count,
        ctl: pmc?.ctl,
        atl: pmc?.atl,
        tsb: pmc?.tsb,
      }
    })
  }, [weeks, activitiesByDate, pmcByDate, today])

  return {
    weeks,
    weekSummaries,
    activitiesByDate,
    maintenanceByDate,
    healthDailyByDate,
    healthSleepByDate,
    healthHRVByDate,
  }
}

export type CalendarWeekData = ReturnType<typeof useCalendarWeeks>

export function useCalendarYear(
  selectedYear: number,
  mode: YearViewMode | null,
  maintenanceEntries: CalendarMaintenanceEntry[],
) {
  // ── Fetch Year Activities (for Calendar + Heatmap) ────────────────────────
  const yearStart = `${selectedYear}-01-01`
  const yearEnd = `${selectedYear}-12-31`

  const { data: yearActivitiesData } = useQuery({
    queryKey: ['activities-year', yearStart, yearEnd],
    queryFn: () =>
      fetchActivities(undefined, 1000, 'started_at', 'desc', {
        dateFrom: yearStart,
        dateTo: yearEnd,
      }),
    enabled: mode === 'calendar',
  })

  const yearActivities = yearActivitiesData?.activities ?? NO_ACTIVITIES
  const yearMaintenanceByDate = useMemo(
    () => entriesByDay(maintenanceEntries, yearStart, yearEnd),
    [maintenanceEntries, yearStart, yearEnd],
  )

  const yearActivitiesByDate = useMemo(() => activitiesByDay(yearActivities), [yearActivities])

  const { data: yearLoad } = useQuery({
    queryKey: ['calendar-pmc', yearStart, yearEnd],
    queryFn: () => fetchPMC(yearStart, yearEnd),
    enabled: mode === 'heatmap',
  })

  return { activitiesByDate: yearActivitiesByDate, maintenanceByDate: yearMaintenanceByDate, load: yearLoad ?? NO_LOAD }
}
