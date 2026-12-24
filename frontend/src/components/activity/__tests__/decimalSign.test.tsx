import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { buildTooltipPosLine } from '../charts/chartOptions'
import type { ChartData } from '../charts/chartData'
import { RunningDynamicsStats } from '../RunningDynamicsStats'

const user = vi.hoisted(() => ({ locale: 'de', units: 'metric' }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => user }))

const activity = { avg_vertical_oscillation_mm: 83, avg_stance_time_balance_pct: 49.2 } as Activity

describe('decimal sign of activity values', () => {
  beforeEach(() => {
    user.locale = 'de'
  })

  it('follows the app language in the value tiles', async () => {
    const { unmount } = render(<RunningDynamicsStats activity={activity} />)
    expect(screen.getByText('8,3 cm')).toBeInTheDocument()
    expect(screen.getByText('49,2 / 50,8 %')).toBeInTheDocument()
    unmount()

    user.locale = 'en'
    await i18n.changeLanguage('en')
    render(<RunningDynamicsStats activity={activity} />)
    expect(screen.getByText('8.3 cm')).toBeInTheDocument()
  })

  it('follows the app language in the position line of the charts', () => {
    expect(buildTooltipPosLine(12.34, 'distance', {} as ChartData, undefined)).toBe('12,3\u202fkm')
  })
})
