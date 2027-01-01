import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { fetchGeoNotice, type GeoNotice } from '@/api/geoNotices'
import { i18n } from '@/i18n/i18n'
import { TrailClosureCard } from './TrailClosureCard'

vi.mock('@/api/geoNotices', () => ({ fetchGeoNotice: vi.fn() }))

const notice = (more: Partial<GeoNotice> = {}): GeoNotice => ({
  id: 1,
  kind: 'closure',
  reason: 'logging',
  activities: ['access', 'dogs'],
  names: { de: 'Erfundener Steig' },
  descriptions: { de: '<b>Bitte</b> meiden' },
  url: 'https://example.test/notice',
  from: '2030-01-01T00:00:00Z',
  until: '2030-02-01T00:00:00Z',
  end_provisional: false,
  first_day: '2030-01-01',
  last_day: '2030-01-31',
  one_way: false,
  organization: { name: 'Erfundenes Amt' },
  publisher: { name: 'Erfundener Park', url: 'https://example.test/park' },
  credit: {
    author: { name: 'Erfundener Park' },
    license: { name: 'Lizenz 1', uri: 'https://example.test/license' },
    required: true,
    datasets: [{ title: 'Erfundene Daten', url: 'https://example.test/data' }],
  },
  source: { name: 'Quelle', url: 'https://example.test' },
  last_success: '2030-01-05T10:00:00Z',
  stale: false,
  ...more,
})

function renderCard(ids = [1], onClose = vi.fn()) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } })}>
      <TrailClosureCard selection={{ ids, point: { x: 5, y: 5 } }} containerRef={{ current: null }} onClose={onClose} />
    </QueryClientProvider>,
  )
  return onClose
}

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      disconnect() {}
    },
  )
})

it('names both years of a notice that began in the current one', async () => {
  const year = new Date().getFullYear()
  vi.mocked(fetchGeoNotice).mockResolvedValue(notice({ first_day: `${year}-08-03`, last_day: `${year + 1}-06-30` }))
  renderCard()
  expect(await screen.findByText(`3. Aug. ${year} – 30. Juni ${year + 1}`)).toBeTruthy()
})

it('shows what is known, with texts from outside as text and the credit with its links', async () => {
  vi.mocked(fetchGeoNotice).mockResolvedValue(notice())
  renderCard()
  expect(await screen.findByRole('heading', { name: 'Erfundener Steig' })).toBeTruthy()
  expect(screen.getByText('<b>Bitte</b> meiden')).toBeTruthy()
  expect(screen.getByText('Holzarbeiten')).toBeTruthy()
  expect(screen.getByText('Betreten und Hunde')).toBeTruthy()
  expect(screen.getByText(/1\. Jan\. 2030 – 31\. Jan\. 2030/)).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Lizenz 1' }).getAttribute('href')).toBe('https://example.test/license')
  expect(screen.getByRole('link', { name: 'Erfundene Daten' })).toBeTruthy()
  expect(screen.getByText(/, von Skadia aufbereitet$/)).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Zur Meldung' }).getAttribute('href')).toBe('https://example.test/notice')
  expect(screen.queryByText(/Text auf/)).toBeNull()
})

it('says when the end is open, the text is in another language and the state is old', async () => {
  vi.mocked(fetchGeoNotice).mockResolvedValue(
    notice({
      end_provisional: true,
      day_from: '08:00',
      day_until: '18:00',
      one_way: true,
      descriptions: { fr: 'texte' },
      stale: true,
    }),
  )
  renderCard()
  expect(await screen.findByText('ab 1. Jan. 2030, Ende offen, täglich 08:00–18:00')).toBeTruthy()
  expect(screen.getByText('Vorläufiges Datum der Quelle: 31. Jan. 2030')).toBeTruthy()
  expect(screen.getByText('Text auf Französisch')).toBeTruthy()
  expect(screen.getByText('texte').lang).toBe('fr')
  expect(screen.getByRole('heading', { name: 'Erfundener Steig' }).lang).toBe('')
  expect(screen.getByText('Gilt nur in einer Richtung des Wegs.')).toBeTruthy()
  expect(screen.getByText(/^Veraltet, letzter Stand/)).toBeTruthy()
})

it('names the source for notices that the author does not offer', async () => {
  const { credit } = notice()
  vi.mocked(fetchGeoNotice).mockResolvedValue(notice({ credit: { ...credit, datasets: [] } }))
  renderCard()
  const title = await screen.findByRole('link', { name: 'Sperrungen und Hinweise über Quelle' })
  expect(title.getAttribute('href')).toBe('https://example.test')
})

it('names every other language of the title and the text', async () => {
  vi.mocked(fetchGeoNotice).mockResolvedValue(notice({ names: { it: 'titolo' }, descriptions: { fr: 'texte' } }))
  renderCard()
  expect((await screen.findByRole('heading', { name: 'titolo' })).lang).toBe('it')
  expect(screen.getByText('Text auf Italienisch und Französisch')).toBeTruthy()
})

it('says that the source gives no details', async () => {
  vi.mocked(fetchGeoNotice).mockResolvedValue(notice({ descriptions: {}, names: {}, url: undefined }))
  renderCard()
  expect(await screen.findByText('Die Quelle nennt keine Einzelheiten.')).toBeTruthy()
  expect(screen.queryByRole('link', { name: 'Zur Meldung' })).toBeNull()
})

it('turns the pages of several notices, also when one is gone', async () => {
  vi.mocked(fetchGeoNotice).mockImplementation(async id => {
    if (id === 2) throw new ApiError(404, '')
    return notice({ id, names: { de: `Meldung ${id}` } })
  })
  renderCard([1, 2, 3])
  expect(await screen.findByRole('heading', { name: 'Meldung 1' })).toBeTruthy()
  const next = screen.getByRole('button', { name: 'Nächste Meldung' })
  fireEvent.click(next)
  expect(await screen.findByText('Diese Meldung gibt es nicht mehr.')).toBeTruthy()
  expect(screen.getByText('2 von 3')).toBeTruthy()
  fireEvent.click(next)
  expect(await screen.findByRole('heading', { name: 'Meldung 3' })).toBeTruthy()
  expect((next as HTMLButtonElement).disabled).toBe(true)
})

it('offers another attempt after a failure and closes with Escape', async () => {
  vi.mocked(fetchGeoNotice).mockRejectedValue(new ApiError(500, ''))
  const onClose = renderCard()
  expect(await screen.findByText('Die Meldung lässt sich nicht laden.')).toBeTruthy()
  vi.mocked(fetchGeoNotice).mockResolvedValue(notice())
  fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
  expect(await screen.findByRole('heading', { name: 'Erfundener Steig' })).toBeTruthy()
  fireEvent.keyDown(window, { key: 'Escape' })
  expect(onClose).toHaveBeenCalledOnce()
})
