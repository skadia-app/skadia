import { render } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { SegmentPerformance } from '@/api/segments'
import { SegmentPerformanceChart } from './SegmentPerformanceChart'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'

const state = vi.hoisted(() => ({
  option: undefined as any,
}))

vi.mock('react-router-dom', () => ({
  useNavigate: () => vi.fn(),
}))

vi.mock('echarts/core', () => ({
  default: undefined,
  use: vi.fn(),
}))
vi.mock('echarts/charts', () => ({ LineChart: {}, ScatterChart: {} }))
vi.mock('echarts/components', () => ({ GridComponent: {}, TooltipComponent: {} }))
vi.mock('echarts/renderers', () => ({ CanvasRenderer: {} }))

vi.mock('@/hooks/useECharts', () => ({
  useECharts: (factory: (theme: any) => any) => {
    state.option = factory({ isDark: true, textColor: '#aaa', gridLineColor: '#333' })
    return { current: null }
  },
}))

const basePerformances: SegmentPerformance[] = [
  {
    id: 'p1',
    activity_id: 'activity-1',
    started_at: '2026-05-31T12:00:00Z',
    elapsed_time_s: 180,
    moving_time_s: 180,
    sport_type: 'running',
    leaderboard_sport_type: 'running',
    title: 'Morning run',
    is_reverse: false,
  },
  {
    id: 'p2',
    activity_id: 'activity-2',
    started_at: '2026-06-01T12:00:00Z',
    elapsed_time_s: 170,
    moving_time_s: 170,
    sport_type: 'running',
    leaderboard_sport_type: 'running',
    title: 'Lunch run',
    is_reverse: false,
  },
  {
    id: 'p3',
    activity_id: 'activity-3',
    started_at: '2026-06-02T12:00:00Z',
    elapsed_time_s: 160,
    moving_time_s: 160,
    sport_type: 'running',
    leaderboard_sport_type: 'running',
    title: 'Evening run',
    is_reverse: false,
  },
]

describe('SegmentPerformanceChart formatting', () => {
  beforeEach(() => {
    state.option = undefined
  })

  it('formats tooltip and axis dates with the active i18n locale', async () => {
    await i18n.changeLanguage('en')

    render(<SegmentPerformanceChart performances={basePerformances} />)

    const timestamp = new Date('2026-05-31T12:00:00Z').getTime()
    const tooltip = state.option.tooltip.formatter({
      seriesIndex: 0,
      data: { value: [timestamp, 180] },
    })
    const tick = state.option.xAxis.axisLabel.formatter(timestamp)

    expect(tooltip).toContain('05/31/2026')
    expect(tick).toBe('May 31')
  })

  it('names months and years on the axis over a longer period', async () => {
    await i18n.changeLanguage('en')

    render(
      <SegmentPerformanceChart
        performances={[{ ...basePerformances[0], started_at: '2025-05-31T12:00:00Z' }, basePerformances[1]]}
      />,
    )

    expect(state.option.xAxis.axisLabel.formatter(new Date('2025-05-31T12:00:00Z').getTime())).toBe('May 25')
  })

  it('draws the grid in the color of the theme', () => {
    render(<SegmentPerformanceChart performances={basePerformances} />)
    expect(state.option.yAxis.splitLine.lineStyle.color).toBe('#333')
  })

  it("shows the day of a run in the activity's time zone", async () => {
    await i18n.changeLanguage('en')

    render(
      <SegmentPerformanceChart
        performances={[{ ...basePerformances[0], started_at: '2026-05-31T22:30:00Z', timezone: 'Asia/Tokyo' }]}
      />,
    )

    const timestamp = new Date('2026-05-31T22:30:00Z').getTime()
    const tooltip = state.option.tooltip.formatter({ seriesIndex: 0, data: { value: [timestamp, 180] } })
    expect(tooltip).toContain('06/01/2026')
  })

  it('renders nothing when no performances match', () => {
    const { container } = render(<SegmentPerformanceChart performances={[]} />)
    expect(container).toBeEmptyDOMElement()
  })
})

describe('SegmentPerformanceChart tooltip text', () => {
  it('shows an activity title with markup as text', async () => {
    await i18n.changeLanguage('en')

    render(<SegmentPerformanceChart performances={[{ ...basePerformances[0], title: MARKUP_NAME }]} />)

    const timestamp = new Date('2026-05-31T12:00:00Z').getTime()
    expectMarkupNameAsText(state.option.tooltip.formatter({ seriesIndex: 0, data: { value: [timestamp, 180] } }))
  })
})
