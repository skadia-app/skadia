import { beforeAll, it, vi } from 'vitest'
import { radarTimes } from '@/lib/radar/images'
import { checkRadarTime } from '@/lib/overlayTimeCheck'
import { HEADER_BYTES, MISSING, readHeader } from '@/lib/radar/composite'
import { RadarReader, readRange } from '@/lib/radar/reader'
import { tileAt } from '@/lib/webMercator'
import { load, loadFor, htmlOf } from './mapServices'
import { ACCESS, RIGHTS, checkRadarImages, lastHour } from './radarCheck'

beforeAll(() => {
  vi.stubGlobal('fetch', (address: string, init?: RequestInit) => loadFor('https://example.org', address, init))
})

it('lists a recent radar composite and reads its coverage, license and pixels across origins', async ({ expect }) => {
  const signal = AbortSignal.timeout(45000)
  const now = Date.now()
  const recent = lastHour(await radarTimes(signal, false, now), now)
  const observations = []
  for (const { value, at } of recent) {
    const header = readHeader(await readRange(value, { offset: 0, length: HEADER_BYTES }, signal))
    observations.push({ at, license: header.license, nodes: header.nodes })
  }
  checkRadarImages(observations, now)
  const latest = recent[0].value
  expect(await checkRadarTime(latest, signal)).toBe('shown')
  const reader = new RadarReader()
  for (const zoom of [6, 5]) {
    const pixels = await reader.tile(latest, tileAt([10, 50], zoom), signal)
    expect(
      pixels.some(value => value !== MISSING),
      'coverage at z' + zoom,
    ).toBe(true)
  }
})

it('keeps the license paragraph for composite products', async ({ expect }) => {
  const response = await load(
    'https://raw.githubusercontent.com/EUMETNET/openradardata-documentation/main/docs/1-ORD-API-overview.md',
  )
  expect(response.ok).toBe(true)
  const paragraphs = (await response.text()).split(/\r?\n\s*\r?\n/).map(p => p.trim().replace(/\s+/g, ' '))
  expect(paragraphs.find(p => p.startsWith('The property rights of OPERA composite products'))).toBe(RIGHTS)
})

it('still grants open radar access under the same license', async ({ expect }) => {
  const page = await htmlOf('https://www.eumetnet.eu/observations/opera-radar-animation/')
  const sentences = [...page.querySelectorAll('p')].map(p => p.textContent.trim().replace(/\s+/g, ' '))
  expect(sentences.some(s => s.startsWith(ACCESS))).toBe(true)
})
