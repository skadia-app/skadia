import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { fetchAvalancheStatus, type AvalancheService, type NoticeSourceStatus } from '@/api/geoNotices'
import { i18n } from '@/i18n/i18n'
import { AvalancheReportsRow } from './AvalancheReportsRow'
import type { RowDragProps } from './useLayerDrag'

vi.mock('@/api/geoNotices', () => ({ fetchAvalancheStatus: vi.fn() }))

const answer = (source: Partial<NoticeSourceStatus> = {}, service: Partial<AvalancheService> = {}) =>
  vi.mocked(fetchAvalancheStatus).mockResolvedValue({
    server_time: '2030-01-10T12:00:00Z',
    tile_state: 'a',
    sources: [
      {
        key: 's',
        name: 'Quelle',
        url: 'https://example.test',
        last_success: '2030-01-10T11:50:00Z',
        stale: false,
        unlicensed: 0,
        credits: [
          {
            author: { name: 'Warndienst Muster' },
            license: { name: 'Frei', uri: 'https://example.test/l' },
            required: true,
            datasets: [],
          },
        ],
        ...source,
      },
    ],
    services: [
      {
        id: 'DE-BY',
        source: 's',
        name: 'Warndienst Muster',
        url: 'https://example.test/report',
        feedback: 'https://example.test/feedback',
        until: '2030-01-10T16:00:00Z',
        last_success: '2030-01-10T11:50:00Z',
        stale: false,
        unknown_regions: 0,
        ...service,
      },
    ],
  })

const renderRow = (shown = true) =>
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <AvalancheReportsRow drag={{} as RowDragProps} shown={shown} onChange={vi.fn()} label="Lawinenlage" />
    </QueryClientProvider>,
  )
const expand = () => fireEvent.click(screen.getByRole('button', { name: 'Optionen ausklappen' }))

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.mocked(fetchAvalancheStatus).mockReset()
})

it.each([
  ['never loaded', { last_success: null }, { until: null }, 'Bayern: noch keine Berichte abgerufen'],
  ['an update may be missing', { stale: true }, { stale: true }, /^Bayern: Eine Aktualisierung kann fehlen/],
  ['no report yet', {}, { until: null }, 'Bayern: derzeit kein Bericht in Skadia'],
  [
    'the last one is over',
    {},
    { until: '2030-01-08T16:00:00Z' },
    /^Bayern: derzeit kein gültiger Bericht in Skadia, der letzte/,
  ],
  ['a region is missing', {}, { unknown_regions: 1 }, /^Bayern: 1 Gebiet fehlt/],
  ['regions are missing', {}, { unknown_regions: 2 }, /^Bayern: 2 Gebiete fehlen/],
])('says what is missing: %s', async (_, source, service, text) => {
  answer(source, service)
  renderRow()
  expect(await screen.findByText(text)).toBeTruthy()
})

it('names only the services that are missing from a source that answers', async () => {
  const at = '2030-01-10T09:00:00Z'
  answer()
  const status = await fetchAvalancheStatus()
  const service = (id: string, last_success = at) => ({ ...status.services[0], id, last_success, stale: true })
  vi.mocked(fetchAvalancheStatus).mockResolvedValue({
    ...status,
    services: [...status.services, service('AT-07'), service('CH'), service('AT-02', '2030-01-10T08:00:00Z')],
  })
  renderRow()
  const notes = await screen.findAllByText(/Eine Aktualisierung kann fehlen/)
  expect(notes.map(note => note.textContent?.split(':')[0])).toEqual(['Tirol und Schweiz', 'Kärnten'])
})

it('says nothing about a service with a current report', async () => {
  answer()
  renderRow()
  await vi.waitFor(() => expect(fetchAvalancheStatus).toHaveBeenCalled())
  expect(screen.queryByText(/^Bayern/)).toBeNull()
})

it.each([true, false])('says when the state cannot be loaded, with a network: %s', async online => {
  vi.mocked(fetchAvalancheStatus).mockRejectedValue(new Error('down'))
  onlineManager.setOnline(online)
  try {
    renderRow()
    expect(await screen.findByText('Der Stand der Meldungen lässt sich nicht laden.')).toBeTruthy()
  } finally {
    onlineManager.setOnline(true)
  }
})

it('asks for nothing while the layer is off and closed', () => {
  renderRow(false)
  expect(fetchAvalancheStatus).not.toHaveBeenCalled()
})

it('has the legend, the caveat, the regions and the sources in its options', async () => {
  answer()
  renderRow(false)
  expand()
  for (const text of ['gering', 'mäßig', 'erheblich', 'groß', 'sehr groß', 'Der Dienst gibt keine Stufe an'])
    expect(screen.getByText(text)).toBeTruthy()
  expect(
    screen.getByText('Keine Farbe heißt nicht, dass keine Gefahr besteht. Auch bei Stufe 1 sind Lawinen möglich.'),
  ).toBeTruthy()
  expect(await screen.findByText('Berichte für Bayern.')).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Frei' })).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Beobachtung melden: Warndienst Muster' }).getAttribute('href')).toBe(
    'https://example.test/feedback',
  )
})
