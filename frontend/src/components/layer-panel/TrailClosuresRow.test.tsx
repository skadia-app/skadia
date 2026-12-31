import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { fetchGeoNoticeStatus, type NoticeSourceStatus } from '@/api/geoNotices'
import { i18n } from '@/i18n/i18n'
import type { MapOverlayState } from '@/lib/mapFilterState'
import { TrailClosuresRow } from './TrailClosuresRow'
import type { RowDragProps } from './useLayerDrag'

vi.mock('@/api/geoNotices', () => ({ fetchGeoNoticeStatus: vi.fn() }))

const source = (more: Partial<NoticeSourceStatus> = {}): NoticeSourceStatus => ({
  key: 'invented',
  name: 'Quelle',
  url: 'https://example.test',
  last_success: '2030-01-05T10:00:00Z',
  stale: false,
  unlicensed: 0,
  credits: [
    {
      author: { name: 'Park' },
      license: { name: 'Frei', uri: 'https://example.test/l' },
      required: false,
      datasets: [],
    },
  ],
  ...more,
})

function renderRow(shown = true) {
  const onChange = vi.fn()
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <TrailClosuresRow
        drag={{} as RowDragProps}
        overlayState={{ showTrailClosures: shown, showClimbingClosures: false } as MapOverlayState}
        onOverlayChange={onChange}
        label="Wegsperrungen"
      />
    </QueryClientProvider>,
  )
  return onChange
}
const answer = (more: Partial<NoticeSourceStatus>) =>
  vi
    .mocked(fetchGeoNoticeStatus)
    .mockResolvedValue({ server_time: '2030-01-05T11:00:00Z', tile_state: 'a', sources: [source(more)] })

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.mocked(fetchGeoNoticeStatus).mockReset()
})

it.each([
  ['never loaded', { last_success: null }, 'Noch keine Meldungen abgerufen'],
  ['old', { stale: true }, /^Veraltet, letzter Stand: /],
  ['one without a checked license', { unlicensed: 1 }, '1 Meldung fehlt, weil ihre Lizenz nicht geprüft ist'],
  ['more of them', { unlicensed: 12 }, '12 Meldungen fehlen, weil ihre Lizenz nicht geprüft ist'],
])('says what is missing: %s', async (_, more, text) => {
  answer(more)
  renderRow()
  expect(await screen.findByText(text)).toBeTruthy()
})

it('says when the state cannot be loaded', async () => {
  vi.mocked(fetchGeoNoticeStatus).mockRejectedValue(new Error('down'))
  renderRow()
  expect(await screen.findByText('Der Stand der Meldungen lässt sich nicht laden.')).toBeTruthy()
})

it('says it also in the options of a layer that is off', async () => {
  vi.mocked(fetchGeoNoticeStatus).mockRejectedValue(new Error('down'))
  renderRow(false)
  fireEvent.click(screen.getByRole('button', { name: 'Optionen ausklappen' }))
  expect(await screen.findByText('Der Stand der Meldungen lässt sich nicht laden.')).toBeTruthy()
})

it('asks for nothing while the layer is off and closed', () => {
  renderRow(false)
  expect(fetchGeoNoticeStatus).not.toHaveBeenCalled()
})

it('has the climbing rocks, the caveat and the sources in its options', async () => {
  answer({})
  const onChange = renderRow()
  fireEvent.click(screen.getByRole('button', { name: 'Optionen ausklappen' }))
  fireEvent.click(screen.getByLabelText('Auch gesperrte Kletterfelsen'))
  expect(onChange).toHaveBeenCalledWith('showClimbingClosures', true)
  expect(screen.getByText('Keine Meldung heißt nicht, dass ein Weg frei ist.')).toBeTruthy()
  expect(await screen.findByRole('link', { name: 'Frei' })).toBeTruthy()
})
