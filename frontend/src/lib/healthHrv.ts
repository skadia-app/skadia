import type { HealthHRVEntry } from '@/api/health'

/** Text key for the visible name of each kind of HRV entry. */
const hrvKindLabelKeys = {
  snapshot: 'healthCharts.hrvKinds.snapshot',
  night_avg: 'healthCharts.hrvKinds.nightAverage',
  weekly_avg: 'healthCharts.hrvKinds.weeklyAverage',
} as const satisfies Record<HealthHRVEntry['series_kind'], string>

/** The one place that reads calendar day, value and name of an HRV entry. */
export function readHrvEntry(entry: HealthHRVEntry) {
  return {
    day: entry.calendar_date,
    value: (entry.series_kind === 'weekly_avg' ? entry.weekly_avg_ms : entry.rmssd_ms) ?? null,
    labelKey: hrvKindLabelKeys[entry.series_kind],
  }
}

/** The entry to show for each day: its value, else the platform's weekly mean. */
export function hrvEntryByDay(entries: HealthHRVEntry[]): Map<string, HealthHRVEntry> {
  const byDay = new Map<string, HealthHRVEntry>()
  for (const entry of entries) {
    const { day, value } = readHrvEntry(entry)
    if (value == null) continue
    if (entry.is_day_value || (entry.series_kind === 'weekly_avg' && !byDay.has(day))) byDay.set(day, entry)
  }
  return byDay
}

const dayNumber = (day: string) => Date.parse(day) / 86_400_000

/** Mean of the values within the seven calendar days that end on each day. */
export function sevenDayAverages(days: string[], valueByDay: Map<string, number>): (number | null)[] {
  const measured = [...valueByDay].map(([day, value]) => ({ at: dayNumber(day), value }))
  return days.map(day => {
    const at = dayNumber(day)
    const recent = measured.filter(m => m.at <= at && m.at > at - 7)
    if (recent.length === 0) return null
    return Math.round((recent.reduce((sum, m) => sum + m.value, 0) / recent.length) * 10) / 10
  })
}
