import assert from 'node:assert/strict'

export const LICENSE = 'https://creativecommons.org/licenses/by/4.0/ (CC BY 4.0)'
export const RIGHTS =
  'The property rights of OPERA composite products are held by EUMETNET, which has decided to distribute these products under the CC BY 4.0 license.'
export const ACCESS =
  'OPERA radar data are openly available to Members and external users through MeteoGate (OPERA Radar Data (ORD) Service) under a CC BY 4.0 licence.'

interface Observation {
  at: number
  license?: string
  nodes?: string
}

export function lastHour<T extends { at: number }>(images: T[], now: number) {
  return images.filter(({ at }) => now >= at && now - at < 3600000)
}

export function checkRadarImages(images: Observation[], now: number) {
  const recent = lastHour(images, now)
  assert(recent.length > 0, 'No radar observation in the past hour')
  const countries = new Set<string>()
  for (const { license, nodes } of recent) {
    assert.equal(license, LICENSE, 'Radar image license changed')
    for (const [, country] of (nodes ?? '').matchAll(/'([a-z]{2})[a-z0-9]+'/g)) countries.add(country)
  }
  for (const country of ['ch', 'de', 'fr', 'si']) assert(countries.has(country), 'Radar data missing from ' + country)
  for (const country of ['at', 'it']) assert(!countries.has(country), 'Review radar coverage note for ' + country)
}
