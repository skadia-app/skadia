import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { yearColor } from '../yearColor'
import YearProgressionChart from '../YearProgressionChart'

const api = vi.hoisted(() => ({ fetchYearProgression: vi.fn(), fetchYearProgressionRolling: vi.fn() }))
vi.mock('@/api/analytics', () => api)
vi.mock('@/api/stats', () => ({ fetchSportTypeStats: vi.fn(async () => []) }))
vi.mock('@/lib/globalSportSettings', () => ({ useGlobalSportSettings: () => ({ hideUnused: false }) }))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useAccountToday: () => '2026-06-15',
}))
const setOption = vi.hoisted(() => vi.fn())
vi.mock('echarts/core', () => ({
  use: vi.fn(),
  connect: vi.fn(),
  init: vi.fn(() => ({
    setOption,
    dispatchAction: vi.fn(),
    resize: vi.fn(),
    dispose: vi.fn(),
    on: vi.fn(),
    off: vi.fn(),
  })),
}))
vi.mock('../chartBrushZoom', async importOriginal => ({
  ...(await importOriginal<typeof import('../chartBrushZoom')>()),
  bindLineXBrushZoom: () => () => {},
}))

global.ResizeObserver = class {
  observe() {}
  unobserve() {}
  disconnect() {}
}

function year(number: number, total = number) {
  const monthly = [total, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0]
  return { year: number, monthly, cumulative: monthly.map(() => total), total }
}

/** The line colors the charts drew each year with. */
function lineColors(name: string): string[] {
  const series = setOption.mock.calls.flatMap(([option]) => option.series ?? []) as Array<{
    name: string
    itemStyle: { color: string }
  }>
  return series.filter(line => line.name === name).map(line => line.itemStyle.color)
}

/** How the charts drew each year, one entry per drawing. */
function drawn(name: string) {
  const series = setOption.mock.calls.flatMap(([option]) => option.series ?? []) as Array<{
    name: string
    type: 'line' | 'bar'
    lineStyle?: { type?: string }
    itemStyle: { borderType?: string }
  }>
  return series.filter(entry => entry.name === name)
}

/** The relative luminance of a #rrggbb color, as WCAG defines it. */
function luminance(color: string): number {
  const [r, g, b] = [1, 3, 5].map(at => {
    const part = Number.parseInt(color.slice(at, at + 2), 16) / 255
    return part <= 0.03928 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function show(url = '/analytics/training') {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[url]}>
        <YearProgressionChart />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  api.fetchYearProgression.mockResolvedValue({
    metric: 'distance_m',
    best_year: 2026,
    // The large view offers no button for a year without figures.
    years: [year(2021, 0), year(2022), year(2023), year(2024), year(2025), year(2026)],
  })
  api.fetchYearProgressionRolling.mockResolvedValue({ metric: 'distance_m', best_year: 0, years: [] })
})

describe('YearProgressionChart', () => {
  it('asks for the same figures in the large view as on the page', async () => {
    show('/analytics/training?sport_type=cycling%3Aroad&country=AT')
    await screen.findByRole('button', { name: '2026' })

    fireEvent.click(screen.getByRole('button', { name: 'Vollbild öffnen' }))
    await screen.findByRole('dialog')

    for (const [query] of api.fetchYearProgression.mock.calls) {
      expect(Object.fromEntries(new URLSearchParams(query as string))).toEqual({
        metric: 'distance_m',
        sport_type: 'cycling:road',
        country: 'AT',
      })
    }
  })

  it('draws each year in one color, on buttons, lines and in the table', async () => {
    show()
    await screen.findByRole('button', { name: '2026' })
    fireEvent.click(screen.getByRole('button', { name: 'Vollbild öffnen' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByRole('table')

    // The last three years are selected.
    for (const name of ['2024', '2025', '2026']) {
      const colors = new Set(lineColors(name))
      expect([...colors], name).toHaveLength(1)
      const [color] = colors
      for (const mark of screen.getAllByText(name)) expect(mark, name).toHaveStyle({ backgroundColor: color })
    }
  })

  it('tells years that share a color apart by their line, also on the buttons', async () => {
    api.fetchYearProgression.mockResolvedValue({
      metric: 'distance_m',
      best_year: 2026,
      years: [year(2010), year(2018), year(2026)],
    })
    show()
    await screen.findByRole('button', { name: '2026' })
    await waitFor(() => expect(drawn('2026')).not.toHaveLength(0))
    expect(new Set([2010, 2018, 2026].map(yearColor)).size).toBe(1)

    for (const [name, line] of [
      ['2026', 'solid'],
      ['2018', 'dashed'],
      ['2010', 'dotted'],
    ]) {
      expect([...new Set(drawn(name).map(entry => entry.lineStyle?.type))], name).toEqual([line])
    }

    const sample = (name: string) => screen.getByRole('button', { name }).querySelector('span')
    // Selected buttons are filled with the color, so the sample shows the line alone.
    expect(sample('2026')).toBeNull()
    expect(sample('2018')).toHaveStyle({ borderTopStyle: 'dashed' })
    expect(sample('2010')).toHaveStyle({ borderTopStyle: 'dotted' })

    fireEvent.click(screen.getByRole('button', { name: '2018' }))
    expect(sample('2018')).toHaveStyle({ borderTopStyle: 'dashed' })

    fireEvent.click(screen.getByRole('button', { name: '2018' }))
    setOption.mockClear()
    fireEvent.click(screen.getByRole('button', { name: 'Balken' }))
    expect(drawn('2018').find(entry => entry.type === 'bar')?.itemStyle.borderType).toBe('dashed')
    expect(drawn('2026').find(entry => entry.type === 'bar')?.itemStyle.borderType).toBeUndefined()

    setOption.mockClear()
    fireEvent.click(screen.getByRole('button', { name: 'Vollbild öffnen' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByRole('table')
    expect([...new Set(drawn('2018').map(entry => entry.lineStyle?.type))]).toEqual(['dashed'])
    expect(within(dialog).getByRole('button', { name: '2018' }).querySelector('span')).toHaveStyle({
      borderTopStyle: 'dashed',
    })
  })

  it('writes dark on the year colors, which white would not read on', async () => {
    for (let number = 2019; number <= 2026; number++) {
      const contrast = (luminance(yearColor(number)) + 0.05) / (luminance('#0a0a0a') + 0.05)
      expect(contrast, yearColor(number)).toBeGreaterThanOrEqual(4.5)
    }

    show()
    await screen.findByRole('button', { name: '2026' })
    fireEvent.click(screen.getByRole('button', { name: 'Vollbild öffnen' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByRole('table')

    for (const mark of screen.getAllByText('2026')) {
      expect(mark).toHaveClass('text-neutral-950')
      expect(mark).not.toHaveClass('text-white')
    }
  })
})
