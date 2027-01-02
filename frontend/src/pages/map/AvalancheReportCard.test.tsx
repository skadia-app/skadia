import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { fetchAvalancheReport, type AvalancheReport } from '@/api/geoNotices'
import { i18n } from '@/i18n/i18n'
import { AvalancheReportCard } from './AvalancheReportCard'

vi.mock('@/api/geoNotices', () => ({ fetchAvalancheReport: vi.fn() }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

const NOW = Date.parse('2030-01-10T12:00:00Z') / 1000

const report = (more: Partial<AvalancheReport> = {}): AvalancheReport => ({
  region: 'XX-01',
  names: { de: 'Mustertal', en: 'Sample valley' },
  level: 3,
  ratings: [
    { level: 3, step: '+', above: '2400', time: 'all_day' },
    { level: 2, below: '2400', time: 'earlier' },
  ],
  problems: [{ type: 'wind_slab', aspects: ['N', 'NE'], above: 'treeline', time: 'later' }],
  published: '2030-01-09T15:30:00Z',
  titles: { de: 'Vorsicht im Hochgebirge.' },
  texts: { de: 'Erste Zeile.\nZweite Zeile.' },
  url: 'https://example.test/report',
  from: '2030-01-09T16:00:00Z',
  until: '2030-01-10T16:00:00Z',
  publisher: { name: 'Warndienst Muster', url: 'https://example.test' },
  credit: {
    author: { name: 'Warndienst Muster' },
    license: { name: 'Frei', uri: 'https://example.test/l' },
    required: true,
    datasets: [{ title: 'Bericht', url: 'https://example.test/report' }],
  },
  source: { name: 'Quelle', url: 'https://example.test' },
  last_success: '2030-01-10T11:50:00Z',
  stale: false,
  ...more,
})

const client = () => new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } })
const card = (queries: QueryClient, tileState = 'a') => (
  <QueryClientProvider client={queries}>
    <AvalancheReportCard
      selection={{ region: 'XX-01', point: { x: 0, y: 0 } }}
      tileState={tileState}
      now={NOW}
      containerRef={{ current: null }}
      onClose={vi.fn()}
    />
  </QueryClientProvider>
)
const show = (more: Partial<AvalancheReport> = {}) => {
  vi.mocked(fetchAvalancheReport).mockResolvedValue(report(more))
  render(card(client()))
}

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.mocked(fetchAvalancheReport).mockReset()
})

it('shows the level, the words of the service and where they apply', async () => {
  show()
  expect(await screen.findByText('Mustertal')).toBeTruthy()
  expect(screen.getByText('Lawinengefahr: erheblich')).toBeTruthy()
  expect(screen.getByText('Vorsicht im Hochgebirge.')).toBeTruthy()
  expect(screen.getByText(/^oberhalb 2\.?400 m: 3\+, erheblich$/)).toBeTruthy()
  expect(screen.getByText(/^unterhalb 2\.?400 m, zuerst: 2, mäßig$/)).toBeTruthy()
  expect(screen.getByText('Triebschnee: oberhalb der Waldgrenze, später am Tag, N NO')).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Aktueller amtlicher Bericht' }).getAttribute('href')).toBe(
    'https://example.test/report',
  )
  expect(screen.getByText('Gekürzt und von Skadia aufbereitet. Maßgeblich ist der amtliche Bericht.')).toBeTruthy()
  expect(screen.queryByText(/^Text auf/)).toBeNull()
  expect(screen.queryByText(/abgelaufen/)).toBeNull()
})

it('names the language of the words when it is not the own one', async () => {
  await i18n.changeLanguage('es')
  show()
  expect((await screen.findByText('Vorsicht im Hochgebirge.')).getAttribute('lang')).toBe('de')
  expect(screen.getByText(/alemán/)).toBeTruthy()
})

it('says first that a report is over, and shows its level only as the last one', async () => {
  show({ until: '2030-01-10T12:00:00Z', ratings: [{ level: 3, time: 'all_day' }] })
  expect(await screen.findByText(/^Dieser Bericht ist abgelaufen/)).toBeTruthy()
  expect(screen.getByText('Zuletzt Stufe 3, erheblich')).toBeTruthy()
  expect(screen.queryByText('Lawinengefahr: erheblich')).toBeNull()
})

it.each([
  ['no_report', 'Für dieses Gebiet gibt es keinen Bericht.'],
  ['not_rated', 'Der Warndienst gibt keine Gefahrenstufe an.'],
  ['no_snow', 'Kein Schnee, daher keine Gefahrenstufe.'],
  ['unreadable', /^Skadia kann die Gefahrenstufe nicht lesen/],
  ['old_regions', /^Skadia kennt die aktuellen Gebietsgrenzen nicht/],
] as const)('names the reason for a missing level: %s', async (no_level, text) => {
  show({ level: null, no_level, ratings: [], problems: [], titles: {}, texts: {}, published: undefined })
  expect(await screen.findByText(text)).toBeTruthy()
})

it('says that an update may be missing', async () => {
  show({ stale: true })
  expect(await screen.findByText(/^Eine Aktualisierung kann fehlen/)).toBeTruthy()
  expect(screen.queryByText(/^Zuletzt abgerufen/)).toBeNull()
})

it.each([
  ['the server fails', true],
  ['the device has no network', false],
])('keeps the report when it cannot be asked for again, and says so: %s', async (_, online) => {
  vi.mocked(fetchAvalancheReport).mockResolvedValueOnce(report()).mockRejectedValue(new Error('down'))
  const queries = client()
  render(card(queries))
  expect(await screen.findByText(/^Zuletzt abgerufen/)).toBeTruthy()
  onlineManager.setOnline(online)
  try {
    await act(() => queries.invalidateQueries())
    expect(await screen.findByText(/^Eine Aktualisierung kann fehlen/)).toBeTruthy()
    expect(screen.getByText('Lawinengefahr: erheblich')).toBeTruthy()
  } finally {
    onlineManager.setOnline(true)
  }
})

it('notices that its source fails while it is open', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    vi.mocked(fetchAvalancheReport)
      .mockResolvedValueOnce(report())
      .mockResolvedValue(report({ stale: true }))
    render(card(client()))
    expect(await screen.findByText(/^Zuletzt abgerufen/)).toBeTruthy()
    await act(() => vi.advanceTimersByTimeAsync(5 * 60_000))
    expect(await screen.findByText(/^Eine Aktualisierung kann fehlen/)).toBeTruthy()
  } finally {
    vi.useRealTimers()
  }
})

it('never shows a level without a limit that it could not read', async () => {
  show({ ratings: [{ level: 3, time: 'all_day', unclear: true }] })
  expect(await screen.findByText('Höhe oder Tageszeit nicht lesbar: 3, erheblich')).toBeTruthy()
})

it('says of a region without a report only that the issue is over', async () => {
  show({ until: '2030-01-10T12:00:00Z', level: null, no_level: 'no_report', ratings: [], problems: [] })
  expect(await screen.findByText(/hatte der Dienst für dieses Gebiet keinen Bericht/)).toBeTruthy()
  expect(screen.queryByText(/^Dieser Bericht ist abgelaufen/)).toBeNull()
  expect(screen.queryByText('Für dieses Gebiet gibt es keinen Bericht.')).toBeNull()
})

it('shows the next report of the same region while it is open', async () => {
  vi.mocked(fetchAvalancheReport)
    .mockResolvedValueOnce(report())
    .mockResolvedValue(report({ level: 4 }))
  const queries = client()
  const { rerender } = render(card(queries))
  expect(await screen.findByText('Lawinengefahr: erheblich')).toBeTruthy()
  rerender(card(queries, 'b'))
  expect(screen.getByText('Lawinengefahr: erheblich')).toBeTruthy()
  expect(await screen.findByText('Lawinengefahr: groß')).toBeTruthy()
})

it('says when there is no report any more or it cannot be loaded', async () => {
  vi.mocked(fetchAvalancheReport).mockRejectedValue(new ApiError(404, 'not_found'))
  const { unmount } = render(card(client()))
  expect(await screen.findByText('Für dieses Gebiet ist kein Bericht mehr gespeichert.')).toBeTruthy()
  unmount()
  vi.mocked(fetchAvalancheReport).mockRejectedValue(new Error('down'))
  render(card(client()))
  expect(await screen.findByText('Der Lawinenbericht lässt sich nicht laden.')).toBeTruthy()
})
