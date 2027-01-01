import HRVAnalysisChart from '@/components/analytics/health/HRVAnalysis'
import SleepAnalysisChart from '@/components/analytics/health/SleepAnalysis'
import WeightChart from '@/components/analytics/health/WeightChart'
import HealthMetricsGrid from '@/components/analytics/health/HealthMetricsGrid'
import StressChart from '@/components/analytics/health/StressChart'
import SpO2Chart from '@/components/analytics/health/SpO2Chart'
import BloodPressureChart from '@/components/analytics/health/BloodPressureChart'
import FitnessAgeChart from '@/components/analytics/health/FitnessAgeChart'
import HRVCorrelationChart from '@/components/analytics/health/HRVCorrelationChart'
import GlucoseChart from '@/components/analytics/health/GlucoseChart'
import { HealthRangeProvider } from '@/components/analytics/filters/HealthRangeContext'
import HealthRangePresetBar from '@/components/analytics/filters/HealthRangePresetBar'
import { TabFilterNote } from '@/components/analytics/filters/FilterNotes'

// ── HealthTab ─────────────────────────────────────────────────────────────────

export default function HealthTab() {
  return (
    <HealthRangeProvider>
      <div className="space-y-6">
        <TabFilterNote tab="health" />

        {/* Newest values, whatever the range */}
        <HealthMetricsGrid />

        {/* Range of all charts below */}
        <HealthRangePresetBar />

        <HRVAnalysisChart />

        <SleepAnalysisChart />

        <WeightChart />

        <StressChart />

        <SpO2Chart />

        {/* Glucose — full width, only rendered when user has glucose data */}
        <GlucoseChart />

        <BloodPressureChart />

        <FitnessAgeChart />

        <HRVCorrelationChart />
      </div>
    </HealthRangeProvider>
  )
}
