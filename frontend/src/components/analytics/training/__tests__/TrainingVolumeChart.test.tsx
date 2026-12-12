import { render } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { sportLabel } from '@/lib/sportTaxonomy'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'

const state = vi.hoisted(() => ({
  option: undefined as any,
  data: [] as Array<{ period: string; sport_type: string; value: number }>,
}))

vi.mock('echarts/core', () => ({ default: undefined, use: vi.fn() }))
vi.mock('echarts/charts', () => ({ LineChart: {}, BarChart: {} }))
vi.mock('echarts/components', () => ({
  GridComponent: {},
  TooltipComponent: {},
  LegendComponent: {},
  DataZoomComponent: {},
  ToolboxComponent: {},
  BrushComponent: {},
}))
vi.mock('echarts/renderers', () => ({ CanvasRenderer: {} }))

vi.mock('@tanstack/react-query', async importOriginal => ({
  ...(await importOriginal<typeof import('@tanstack/react-query')>()),
  useQuery: () => ({ data: state.data, isLoading: false, isError: false }),
}))

vi.mock('@/hooks/useECharts', () => ({
  useECharts: (getOption: () => any) => {
    state.option = getOption()
    return { current: null }
  },
}))

vi.mock('@/lib/analyticsFilters', () => ({
  useAnalyticsFilters: () => ({ toQueryString: () => '' }),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

import TrainingVolumeChart from '../TrainingVolumeChart'

describe('TrainingVolumeChart tooltip text', () => {
  it('shows an imported sport type with markup as text', async () => {
    await i18n.changeLanguage('en')
    state.data = [{ period: '2026-05', sport_type: MARKUP_NAME, value: 1000 }]

    render(<TrainingVolumeChart />)

    const series = state.option.series[0]
    expect(series.name).toBe(sportLabel(MARKUP_NAME))
    expect(series.name).toMatch(/<img [^>]*>.*<a [^>]*>/i)
    const html = state.option.tooltip.formatter([
      { seriesName: series.name, value: 1000, axisValueLabel: '2026-05', color: '#000' },
    ])
    expectMarkupNameAsText(html, sportLabel(MARKUP_NAME))
  })
})
