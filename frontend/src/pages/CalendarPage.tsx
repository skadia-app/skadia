import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useNavigate } from 'react-router-dom'
import { startOfWeek } from 'date-fns'
import { dateFnsLocaleForLanguage } from '@/lib/format'
import { localeForLanguage } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useCalendarMaintenance } from '@/components/calendar/useCalendarMaintenance'
import { MaintenanceLegend } from '@/components/calendar/CalendarMaintenance'
import CalendarControls from '@/components/calendar/CalendarControls'
import WeekGridView from '@/components/calendar/WeekGridView'
import YearCalendarView from '@/components/calendar/YearCalendarView'
import YearHeatmapView from '@/components/calendar/YearHeatmapView'
import {
  useCalendarWeeks,
  useCalendarYear,
  type ViewTab,
  type YearViewMode,
} from '@/components/calendar/useCalendarData'

export { formatCalendarDayHeading } from '@/components/calendar/calendarDates'

export default function CalendarPage() {
  const { t, i18n } = useTranslation()
  const navigate = useNavigate()
  const [tab, setTab] = useState<ViewTab>('weeks')
  const [yearViewMode, setYearViewMode] = useState<YearViewMode>('calendar')
  const [selectedYear, setSelectedYear] = useState(() => new Date().getFullYear())
  // Persist the health display choice independently of the selected view.
  const [showHealthData, setShowHealthData] = useState<boolean>(() => {
    try {
      const s = localStorage.getItem('skadia-cal-health')
      return s === null ? true : s === 'true'
    } catch {
      return true
    }
  })

  function toggleHealthData() {
    setShowHealthData(prev => {
      const next = !prev
      try {
        localStorage.setItem('skadia-cal-health', String(next))
      } catch {}
      return next
    })
  }

  // anchorDate = the Monday of the "most recent" week shown.
  // We start with "this week's Monday" so the current week is visible.
  const [anchorDate, setAnchorDate] = useState<Date>(() => startOfWeek(new Date(), { weekStartsOn: 1 }))

  const maintenance = useCalendarMaintenance()
  const weeks = useCalendarWeeks(anchorDate, showHealthData && tab === 'weeks', maintenance.entries)
  const year = useCalendarYear(selectedYear, tab === 'year' ? yearViewMode : null, maintenance.entries)
  const language = supportedLanguageFrom(i18n.language)
  const locale = localeForLanguage(language)
  const dateLocale = dateFnsLocaleForLanguage(language)
  const dayLabels = Object.values(t('calendar.weekdaysShort', { returnObjects: true }) as Record<string, string>)

  return (
    <div>
      <CalendarControls
        tab={tab}
        setTab={setTab}
        yearViewMode={yearViewMode}
        setYearViewMode={setYearViewMode}
        selectedYear={selectedYear}
        setSelectedYear={setSelectedYear}
        anchorDate={anchorDate}
        setAnchorDate={setAnchorDate}
        showHealthData={showHealthData}
        toggleHealthData={toggleHealthData}
        maintenance={maintenance}
      />
      {maintenance.active &&
        maintenance.shown &&
        (tab === 'year'
          ? yearViewMode === 'calendar' && year.maintenanceByDate.size > 0
          : weeks.maintenanceByDate.size > 0) && <MaintenanceLegend />}
      {tab === 'weeks' ? (
        <WeekGridView
          {...weeks}
          dayLabels={dayLabels}
          navigate={navigate}
          showHealthData={showHealthData}
          t={t}
          locale={locale}
          dateLocale={dateLocale}
        />
      ) : yearViewMode === 'calendar' ? (
        <YearCalendarView
          year={selectedYear}
          activitiesByDate={year.activitiesByDate}
          maintenanceByDate={year.maintenanceByDate}
          navigate={navigate}
          monthDayLabels={dayLabels}
          locale={locale}
          dateLocale={dateLocale}
        />
      ) : (
        <YearHeatmapView load={year.load} year={selectedYear} />
      )}
    </div>
  )
}
