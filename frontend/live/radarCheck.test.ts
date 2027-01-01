import { expect, it } from 'vitest'
import { checkRadarImages, LICENSE } from './radarCheck'

const now = Date.UTC(2031, 0, 1, 1)
const recent = now - 300000
const nodes = "'chabc', 'deabc', 'frabc', 'siabc'"
const image = { at: recent, license: LICENSE, nodes }

it('uses all recent contributors while excluding old and future images', () => {
  const partial = { ...image, nodes: nodes.replace('chabc', 'xxabc') }
  const swiss = { ...image, at: recent - 300000, nodes: "'chabc'" }
  expect(() => checkRadarImages([partial, swiss], now)).not.toThrow()
  for (const at of [now - 3600000, now + 300000]) {
    expect(() => checkRadarImages([{ ...image, at }], now)).toThrow(/past hour/)
    expect(() => checkRadarImages([partial, { ...swiss, at }], now)).toThrow(/missing from ch/)
  }
})

it('flags changes to the license or Alpine participation in any recent observation', () => {
  expect(() => checkRadarImages([image, { ...image, at: recent - 300000, license: 'changed' }], now)).toThrow(/license/)
  for (const country of ['at', 'it'])
    expect(() =>
      checkRadarImages([image, { ...image, at: recent - 300000, nodes: nodes + ", '" + country + "abc'" }], now),
    ).toThrow(/coverage note/)
})
