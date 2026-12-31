import { render } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { PRProgressionChart } from './PRProgressionChart'
import type { PRHistoryEntry } from '@/api/bestEfforts'
import { i18n } from '@/i18n/i18n'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'

const state = vi.hoisted(() => ({
  option: undefined as any,
  queryData: [] as PRHistoryEntry[],
}))

vi.mock('react-router-dom', () => ({
  useNavigate: () => vi.fn(),
}))

vi.mock('@tanstack/react-query', async importOriginal => ({
  ...(await importOriginal<typeof import('@tanstack/react-query')>()),
  useQuery: () => ({
    data: state.queryData,
    isLoading: false,
    isError: false,
  }),
}))

vi.mock('@/hooks/useECharts', () => ({
  useECharts: (getOption: (theme: { textColor: string; gridLineColor: string }) => any) => {
    state.option = getOption({ textColor: '#111827', gridLineColor: '#e5e7eb' })
    return { current: null }
  },
}))

describe('PRProgressionChart formatting', () => {
  beforeEach(() => {
    state.option = undefined
    state.queryData = [
      {
        activity_id: 'activity-1',
        achieved_at: '2026-05-01T12:00:00Z',
        value_numeric: 1234.6,
        rank: 1,
        activity_name: 'Test activity',
      },
    ]
  })

  it('formats tooltip dates, tick dates, and power values with the active locale', () => {
    render(<PRProgressionChart category="power_5min" sportGroup="cycling" isExpanded language="fr" />)

    const timestamp = new Date('2026-05-01T12:00:00Z').getTime()
    const entry = state.queryData[0]
    const tooltip = state.option.tooltip.formatter({ data: [timestamp, 1234.6, entry] })
    const tick = state.option.xAxis.axisLabel.formatter(timestamp)
    const expectedTooltipDate = new Date(timestamp).toLocaleDateString('fr-FR', {
      day: '2-digit',
      month: 'short',
      year: 'numeric',
    })
    const expectedTickDate = new Date(timestamp).toLocaleDateString('fr-FR', {
      month: 'short',
      year: '2-digit',
    })
    const expectedWatts = new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 0 }).format(1235)

    expect(tooltip).toContain(expectedTooltipDate)
    expect(tooltip).toContain(`<b>${expectedWatts} W</b>`)
    expect(tick).toBe(expectedTickDate)
  })
})

describe('PRProgressionChart with a probable measurement error', () => {
  it('names it and gives it no medal', () => {
    const entry: PRHistoryEntry = {
      activity_id: 'activity-1',
      achieved_at: '2026-05-01T12:00:00Z',
      value_numeric: 1900,
      rank: 1,
    }
    const point = (suspicious: boolean) => {
      state.queryData = [{ ...entry, suspicious }]
      render(<PRProgressionChart category="power_5min" sportGroup="cycling" isExpanded language="en" />)
      const data = [new Date(entry.achieved_at).getTime(), 1900, state.queryData[0]]
      const series = state.option.series[0]
      return {
        color: series.itemStyle.color({ data }),
        size: series.symbolSize(data),
        tooltip: state.option.tooltip.formatter({ data }),
      }
    }

    const plausible = point(false)
    const suspicious = point(true)
    expect(suspicious.color).not.toBe(plausible.color)
    expect(suspicious.size).toBeLessThan(plausible.size)
    expect(suspicious.tooltip).toContain(i18n.t('records.suspicious'))
    expect(plausible.tooltip).not.toContain(i18n.t('records.suspicious'))
  })
})

describe('PRProgressionChart tooltip text', () => {
  it('shows an activity name with markup as text', () => {
    state.queryData = [
      {
        activity_id: 'activity-1',
        achieved_at: '2026-05-01T12:00:00Z',
        value_numeric: 1234.6,
        rank: 1,
        activity_name: MARKUP_NAME,
      },
    ]
    render(<PRProgressionChart category="power_5min" sportGroup="cycling" isExpanded language="en" />)

    const timestamp = new Date('2026-05-01T12:00:00Z').getTime()
    expectMarkupNameAsText(state.option.tooltip.formatter({ data: [timestamp, 1234.6, state.queryData[0]] }))
  })
})
