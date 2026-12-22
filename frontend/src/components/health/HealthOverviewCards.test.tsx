import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { HealthOverview, HealthSleep } from '@/api/health'
import { i18n } from '@/i18n/i18n'
import HealthOverviewCards from './HealthOverviewCards'

const userPrefs = vi.hoisted(() => ({ locale: 'en', units: 'imperial' as 'metric' | 'imperial' }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => userPrefs,
}))

describe('HealthOverviewCards', () => {
  it('formats latest weight with the active unit preference', async () => {
    await i18n.changeLanguage('en')

    const data: HealthOverview = {
      latest_weight: {
        user_id: 'user-1',
        calendar_date: '2026-05-31',
        measured_at_utc: '2026-05-31T00:00:00Z',
        weight_g: 70_000,
        bmi: 22.5,
        body_fat_pct: null,
        muscle_mass_g: null,
        bone_mass_g: null,
        source_type: 'manual',
        created_at: '2026-05-31T00:00:00Z',
      },
    }

    render(<HealthOverviewCards data={data} />)

    expect(screen.getByText('154.3 lb')).toBeInTheDocument()
    expect(screen.queryByText('70.0 kg')).not.toBeInTheDocument()
  })

  it('does not expose unknown readiness level codes', async () => {
    await i18n.changeLanguage('de')

    const data: HealthOverview = {
      latest_readiness: {
        user_id: 'user-1',
        calendar_date: '2026-05-31',
        score: 72,
        level: 'BACKEND_ADDED_LEVEL',
        sleep_score: null,
        hrv_weekly_avg_ms: null,
        recovery_time_min: null,
        acwr_pct: null,
        hrv_factor_pct: null,
        sleep_history_factor_pct: null,
        stress_history_factor_pct: null,
        recovery_time_factor_pct: null,
        source_type: 'manual',
        created_at: '2026-05-31T00:00:00Z',
      },
    }

    render(<HealthOverviewCards data={data} />)

    expect(screen.getByText(i18n.t('healthReadiness.levels.unknown'))).toBeInTheDocument()
    expect(document.body).not.toHaveTextContent('BACKEND_ADDED_LEVEL')
  })

  it('names the kind and the day of the latest HRV', async () => {
    await i18n.changeLanguage('en')
    const hrv = {
      user_id: 'example',
      measured_at_utc: '2020-06-15T00:00:00Z',
      calendar_date: '2020-06-16',
      series_kind: 'weekly_avg' as const,
      weekly_avg_ms: 55.4,
      is_day_value: false,
      rmssd_ms: null,
      sdrr_ms: null,
      time_of_day: null,
      source_type: 'garmin',
    }
    const { rerender } = render(<HealthOverviewCards data={{ latest_hrv: hrv }} />)
    expect(screen.getByText('55 ms')).toBeInTheDocument()
    expect(screen.getByText(i18n.t('healthCharts.hrvKinds.weeklyAverage'))).toBeInTheDocument()
    expect(screen.getByText('Jun 16, 2020')).toBeInTheDocument()

    rerender(
      <HealthOverviewCards
        data={{ latest_hrv: { ...hrv, series_kind: 'night_avg', rmssd_ms: 48, is_day_value: true } }}
      />,
    )
    expect(screen.getByText('48 ms')).toBeInTheDocument()
    expect(screen.getByText(i18n.t('healthCharts.hrvKinds.nightAverage'))).toBeInTheDocument()
  })

  it('shows the time asleep of a night without stages', () => {
    const sleep = {
      calendar_date: '2020-06-16',
      deep_seconds: null,
      light_seconds: null,
      rem_seconds: null,
      sleep_seconds: 27_000,
    } as HealthSleep
    render(<HealthOverviewCards data={{ latest_sleep: sleep }} />)
    expect(screen.getByText('7:30')).toBeInTheDocument()
  })
})
