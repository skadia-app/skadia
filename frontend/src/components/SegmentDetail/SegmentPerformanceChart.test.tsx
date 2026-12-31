import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { ComparedPerformance } from '@/lib/segmentOwnTimes'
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
vi.mock('echarts/components', () => ({ GridComponent: {}, MarkLineComponent: {}, TooltipComponent: {} }))
vi.mock('echarts/renderers', () => ({ CanvasRenderer: {} }))

vi.mock('@/hooks/useECharts', () => ({
  useECharts: (factory: (theme: any) => any) => {
    state.option = factory({ isDark: true, textColor: '#aaa', gridLineColor: '#333' })
    return { current: null }
  },
}))

const basePerformances: ComparedPerformance[] = [
  {
    id: 'p1',
    activity_id: 'activity-1',
    started_at: '2026-05-31T12:00:00Z',
    elapsed_time_s: 180,
    moving_time_s: 180,
    sport_type: 'running',
    leaderboard_sport_type: 'running',
    counts: true,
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
    counts: true,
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
    counts: true,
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

    render(<SegmentPerformanceChart dateFiltered={false} versionChanges={[]} performances={basePerformances} />)

    const timestamp = new Date('2026-05-31T12:00:00Z').getTime()
    const tooltip = state.option.tooltip.formatter({
      seriesIndex: 0,
      dataIndex: 0,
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
        dateFiltered={false}
        versionChanges={[]}
        performances={[{ ...basePerformances[0], started_at: '2025-05-31T12:00:00Z' }, basePerformances[1]]}
      />,
    )

    expect(state.option.xAxis.axisLabel.formatter(new Date('2025-05-31T12:00:00Z').getTime())).toBe('May 25')
  })

  it('draws the grid in the color of the theme', () => {
    render(<SegmentPerformanceChart dateFiltered={false} versionChanges={[]} performances={basePerformances} />)
    expect(state.option.yAxis.splitLine.lineStyle.color).toBe('#333')
  })

  it("shows the day of a run in the activity's time zone", async () => {
    await i18n.changeLanguage('en')

    render(
      <SegmentPerformanceChart
        dateFiltered={false}
        versionChanges={[]}
        performances={[{ ...basePerformances[0], started_at: '2026-05-31T22:30:00Z', timezone: 'Asia/Tokyo' }]}
      />,
    )

    const timestamp = new Date('2026-05-31T22:30:00Z').getTime()
    const tooltip = state.option.tooltip.formatter({ seriesIndex: 0, dataIndex: 0, data: { value: [timestamp, 180] } })
    expect(tooltip).toContain('06/01/2026')
  })

  it('limits best, mean, trend and tooltips to comparable points and marks only visible changes', async () => {
    await i18n.changeLanguage('de')
    const old = {
      ...basePerformances[0],
      id: 'old',
      counts: false,
      unranked: 'otherVersion' as const,
      elapsed_time_s: 30,
      title: 'Other ride',
    }
    const change = Date.parse(basePerformances[1].started_at)
    render(
      <SegmentPerformanceChart
        dateFiltered={false}
        versionChanges={[0, change, change + 10 * 86400000]}
        performances={[old, ...basePerformances]}
      />,
    )
    const [points, mean] = state.option.series
    expect(screen.getByText('2:40')).toBeInTheDocument()
    expect(screen.getByText(/Verbesserung/)).toBeInTheDocument()
    expect(mean.data.map((point: number[]) => point[1])).toEqual([170, 170])
    expect(points.data[0].itemStyle).toMatchObject({ color: 'transparent', borderColor: '#aaa' })
    expect(points.data[1].itemStyle).toEqual({ color: '#aaa' })
    expect(points.data[3].symbolSize).toBeGreaterThan(points.data[0].symbolSize)
    expect(points.markLine.data).toEqual([{ xAxis: change }])
    expect(screen.getByText(/^Neue Version ab \d{2}\.\d{2}\.2026, \d{2}:\d{2}$/)).toBeInTheDocument()
    expect(screen.getByText('Andere Version')).toBeInTheDocument()
    expect(points.markLine.lineStyle.color).toBe('#aaa')
    const tooltip = (dataIndex: number) => state.option.tooltip.formatter({ seriesIndex: 0, dataIndex })
    expect(tooltip(0)).toContain('Andere Version')
    expect(tooltip(0)).not.toContain('Beste')
    expect(tooltip(1)).toContain('Morning run')
    expect(tooltip(3)).toContain('Beste')
  })

  it('takes the best time from the ranking and names times that do not count', async () => {
    await i18n.changeLanguage('de')
    const [first, second, third] = basePerformances
    render(
      <SegmentPerformanceChart
        dateFiltered={false}
        versionChanges={[]}
        performances={[
          { ...first, elapsed_time_s: 100, counts: false, unranked: 'notCounted' },
          { ...second, own_rank: 2, own_best_time_s: 160 },
          { ...third, own_rank: 1, own_best_time_s: 160 },
        ]}
      />,
    )
    expect(screen.getByText('2:40')).toBeTruthy()
    expect(screen.getByText('Nicht gewertet')).toBeTruthy()
    expect(screen.queryByText('Andere Version')).toBeNull()
    const [points] = state.option.series
    expect(points.data[0].itemStyle.color).toBe('transparent')
    expect(points.data[2].itemStyle.color).toBe('#FFD700')
    expect(state.option.tooltip.formatter({ seriesIndex: 0, dataIndex: 0 })).toContain('Nicht gewertet')
  })

  it.each([
    [false, 'Noch keine vergleichbaren Zeiten'],
    [true, 'Keine vergleichbaren Zeiten im gewählten Zeitraum'],
  ])('says why there are no statistics without comparable times (date filter: %s)', async (dateFiltered, text) => {
    await i18n.changeLanguage('de')
    render(
      <SegmentPerformanceChart
        dateFiltered={dateFiltered}
        versionChanges={[]}
        performances={basePerformances.map(p => ({ ...p, counts: false, unranked: 'otherVersion' as const }))}
      />,
    )
    expect(screen.getByText(text)).toBeInTheDocument()
    expect(state.option.series[1].data).toEqual([])
    expect(screen.queryByText(/Beste|Verbesserung|Verschlechterung/)).toBeNull()
    const tooltip = state.option.tooltip.formatter({ seriesIndex: 0, dataIndex: 2 })
    expect(tooltip).toContain('Andere Version')
    expect(tooltip).not.toContain('Beste')
  })

  it('explains nothing below the chart while all times compare', async () => {
    await i18n.changeLanguage('en')
    render(<SegmentPerformanceChart dateFiltered={false} versionChanges={[]} performances={basePerformances} />)
    expect(screen.queryByText(/Different version|New version/)).toBeNull()
  })

  it('names no trend for equal times', async () => {
    await i18n.changeLanguage('de')
    const same = basePerformances.map(p => ({ ...p, elapsed_time_s: 180 }))
    render(<SegmentPerformanceChart dateFiltered={false} versionChanges={[]} performances={same} />)
    expect(screen.queryByText(/Verbesserung|Verschlechterung/)).toBeNull()
  })

  it('keeps the heading and says why when the date range has no rides', async () => {
    await i18n.changeLanguage('de')
    render(<SegmentPerformanceChart dateFiltered versionChanges={[0]} performances={[]} />)
    expect(screen.getByText('Leistungsverlauf')).toBeInTheDocument()
    expect(screen.getByText('Keine vergleichbaren Zeiten im gewählten Zeitraum')).toBeInTheDocument()
  })

  it('shows date only for a unique local midnight change and adds time when another version starts the same day', async () => {
    await i18n.changeLanguage('de')
    const localMidnight = new Date(2026, 5, 1, 0, 0, 0, 0).getTime()
    const sameDayLater = new Date(2026, 5, 1, 14, 30, 0, 0).getTime()

    const { rerender } = render(
      <SegmentPerformanceChart
        dateFiltered={false}
        versionChanges={[localMidnight]}
        versionStarts={[localMidnight]}
        performances={basePerformances}
      />,
    )
    expect(screen.getByText('Neue Version ab 01.06.2026')).toBeInTheDocument()

    rerender(
      <SegmentPerformanceChart
        dateFiltered={false}
        versionChanges={[localMidnight]}
        versionStarts={[localMidnight, sameDayLater]}
        performances={basePerformances}
      />,
    )
    expect(screen.getByText('Neue Version ab 01.06.2026, 00:00')).toBeInTheDocument()
  })
})

describe('SegmentPerformanceChart tooltip text', () => {
  it('shows an activity title with markup as text', async () => {
    await i18n.changeLanguage('en')

    render(
      <SegmentPerformanceChart
        dateFiltered={false}
        versionChanges={[]}
        performances={[{ ...basePerformances[0], title: MARKUP_NAME }]}
      />,
    )

    const timestamp = new Date('2026-05-31T12:00:00Z').getTime()
    expectMarkupNameAsText(
      state.option.tooltip.formatter({ seriesIndex: 0, dataIndex: 0, data: { value: [timestamp, 180] } }),
    )
  })
})
