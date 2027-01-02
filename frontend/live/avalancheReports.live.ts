// Asks the avalanche warning services whether Skadia can still read their
// reports, and the collection of their regions whether the shipped outlines
// (services/api/internal/geonotice/regions) and their license are current.
import { createHash } from 'node:crypto'
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { describe, it } from 'vitest'
import { REGIONS, SOURCES, type CheckedSource } from './checkedSources'
import { json, load } from './mapServices'

/** What Skadia reads as a danger level or as the lack of one, in services/api/internal/geonotice/caaml.go. */
const RATINGS = ['low', 'moderate', 'considerable', 'high', 'very_high', 'no_rating', 'no_snow']

interface Limits {
  elevation?: { lowerBound?: string; upperBound?: string }
  validTimePeriod?: string
}

interface Bulletin {
  bulletinID: string
  publicationTime: string
  validTime: { startTime: string; endTime: string }
  regions: { regionID: string }[]
  dangerRatings: ({ mainValue: string } & Limits)[]
  avalancheProblems?: Limits[]
}

interface Region {
  id: string
  start: string
  end: string
  coordinates: unknown
}

/** Skadia refuses a report that applies for longer. */
const MAX_DAYS = 8
/** Skadia reads other altitudes and times of day as unclear. */
const ALTITUDE = /^(treeline|0|[1-9]\d{0,2}|[1-8]\d{3})$/
const TIMES = [undefined, 'all_day', 'earlier', 'later']

const sha256 = (content: string | Buffer) => createHash('sha256').update(content).digest('hex')

const DAY_MS = 24 * 60 * 60_000
const today = () => new Date().toISOString().slice(0, 10)

const month = () => new Date().getUTCMonth()
/** From December to April every source has a report each day. */
const inSeason = () => [0, 1, 2, 3, 11].includes(month())
/** From January to March every single service has one: some end their season before others. */
const inHighSeason = () => month() <= 2

function shippedRegions(service: string): Region[] {
  const file = path.resolve(import.meta.dirname, `../../services/api/internal/geonotice/regions/${service}.json`)
  const { regions } = JSON.parse(readFileSync(file, 'utf8')) as {
    regions: (Partial<Region> & { id: string; geometry: { coordinates: unknown } })[]
  }
  return regions.map(({ id, start = '', end = '', geometry }) => ({
    id,
    start,
    end,
    coordinates: geometry.coordinates,
  }))
}

/** The reports of a language, null for a file that the source does not have, as in summer. */
async function reportsOf(address: string): Promise<Bulletin[] | null> {
  const response = await load(address)
  if (response.status === 404) return null
  if (!response.ok) throw new Error(`${address}: HTTP ${response.status}`)
  const { bulletins } = (await response.json()) as { bulletins?: Bulletin[] }
  if (!Array.isArray(bulletins)) throw new Error(`${address}: no list of reports`)
  return bulletins
}

const WITH_REPORTS = SOURCES.filter(
  (source): source is CheckedSource & { files: Record<string, string> } => source.type === 'avalanche',
)

describe.each(WITH_REPORTS)('$key', ({ files, publishers }) => {
  /** The regions of a report that Skadia takes from this source, with the day it is made for. */
  const own = ({ regions, validTime }: Bulletin) =>
    regions
      .filter(({ regionID }) => publishers.some(({ id }) => regionID.startsWith(`${id}-`)))
      .map(({ regionID }) => ({ id: regionID, day: validTime.endTime.slice(0, 10) }))

  it('has reports that Skadia can read', async ({ expect }) => {
    const bulletins = (await reportsOf(files.de)) ?? []
    for (const { bulletinID, validTime, regions, dangerRatings, avalancheProblems = [] } of bulletins) {
      const days = (Date.parse(validTime.endTime) - Date.parse(validTime.startTime)) / DAY_MS
      expect(days, bulletinID).toBeGreaterThan(0)
      expect(days, bulletinID).toBeLessThanOrEqual(MAX_DAYS)
      expect(regions.length, bulletinID).toBeGreaterThan(0)
      expect(dangerRatings.length, bulletinID).toBeGreaterThan(0)
      for (const { mainValue } of dangerRatings) expect(RATINGS, bulletinID).toContain(mainValue)
      for (const { elevation, validTimePeriod } of [...dangerRatings, ...avalancheProblems]) {
        for (const bound of [elevation?.lowerBound, elevation?.upperBound])
          if (bound) expect(String(bound), bulletinID).toMatch(ALTITUDE)
        expect(TIMES, bulletinID).toContain(validTimePeriod)
      }
    }
    const inReports = bulletins.flatMap(b => [...new Set(own(b).map(({ id }) => id))])
    expect(
      inReports.filter((id, i) => inReports.indexOf(id) !== i),
      'regions in two reports',
    ).toEqual([])
    const known = publishers.flatMap(({ id }) => shippedRegions(id))
    const hasOutline = ({ id, day }: { id: string; day: string }) =>
      known.some(region => region.id === id && region.start <= day && (region.end === '' || day < region.end))
    expect(bulletins.flatMap(own).filter(region => !hasOutline(region))).toEqual([])
    /** The end of the last report for one of the services. */
    const lastEnd = (ids: string[]) =>
      Math.max(
        ...bulletins
          .filter(b => own(b).some(region => ids.some(id => region.id.startsWith(`${id}-`))))
          .map(b => Date.parse(b.validTime.endTime)),
      )
    const services = publishers.map(({ id }) => id)
    if (inSeason()) expect(lastEnd(services), 'the last report').toBeGreaterThan(Date.now() - DAY_MS)
    if (inHighSeason())
      for (const id of services) expect(lastEnd([id]), `the last report of ${id}`).toBeGreaterThan(Date.now() - DAY_MS)
  })

  it('has the same reports in every language', async ({ expect }) => {
    const idsOf = async (address: string) =>
      (await reportsOf(address))?.map(({ bulletinID, publicationTime }) => `${bulletinID} ${publicationTime}`).sort()
    const ids = await idsOf(files.de)
    for (const [language, address] of Object.entries(files)) expect(await idsOf(address), language).toEqual(ids)
  })
})

describe('the outlines of the regions', () => {
  it('still have the license that was read', async ({ expect }) => {
    const response = await load(REGIONS.license_file)
    expect(response.status).toBe(200)
    expect(sha256(Buffer.from(await response.arrayBuffer()))).toBe(REGIONS.license_sha256)
  })

  it.for(WITH_REPORTS.flatMap(({ publishers }) => publishers))('are current for $name', async ({ id }, { expect }) => {
    const { features } = await json<{
      features: {
        properties: { id: string; start_date?: string | null; end_date?: string | null }
        geometry: { coordinates: unknown }
      }[]
    }>(`${REGIONS.url}/-/raw/master/public/micro-regions/${id}_micro-regions.geojson.json`)
    const collected = features.map(({ properties, geometry }) => ({
      id: properties.id,
      start: properties.start_date ?? '',
      end: properties.end_date ?? '',
      coordinates: geometry.coordinates,
    }))
    const periods = (regions: Region[]) =>
      regions
        .filter(({ end }) => end === '' || end > today())
        .map(
          ({ id, start, end, coordinates }) =>
            `${id} from ${start || 'ever'} to ${end || 'now'}, outline ${sha256(JSON.stringify(coordinates))}`,
        )
        .sort()
    // To renew them, run ./cmd/gen-avalanche-regions in services/api.
    expect(periods(shippedRegions(id))).toEqual(periods(collected))
  })
})
