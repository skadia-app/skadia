import { describe, expect, it } from 'vitest'
import { GEODATA_ADMIN_PATH } from '@/components/geodata/AvailableRegions'
import { PREFILL_ADD_PARAM, PREFILL_FEATURES_PARAM, parseFeaturesParam } from '@/pages/settings/AdminDataSubTab'
import { ROUTING_DATA_MARGIN_DEG, routingDataAdminLink, routingDataBBox } from '../routingDataLink'

describe('routingDataBBox', () => {
  it('adds the margin around one point', () => {
    expect(ROUTING_DATA_MARGIN_DEG).toBe(0.2)
    expect(routingDataBBox([[47.1, 11.1]])).toEqual({ min_lon: 10.9, min_lat: 46.9, max_lon: 11.3, max_lat: 47.3 })
  })

  it('spans several points ([lat, lng])', () => {
    expect(
      routingDataBBox([
        [47.5, 11.8],
        [46.25, 10.5],
      ]),
    ).toEqual({ min_lon: 10.3, min_lat: 46.05, max_lon: 12, max_lat: 47.7 })
  })

  it('rounds outward to three decimals', () => {
    expect(routingDataBBox([[47.12345, -11.12345]])).toEqual({
      min_lon: -11.324,
      min_lat: 46.923,
      max_lon: -10.923,
      max_lat: 47.324,
    })
  })

  it('cuts the rectangle to the coordinate range', () => {
    expect(routingDataBBox([[84.95, 179.95]])).toEqual({
      min_lon: 179.75,
      min_lat: 84.75,
      max_lon: 180,
      max_lat: 85,
    })
  })

  it('is null without points or outside the range', () => {
    expect(routingDataBBox([])).toBeNull()
    expect(routingDataBBox([[Number.NaN, 11]])).toBeNull()
    expect(routingDataBBox([[89.5, 11]])).toBeNull()
  })
})

describe('routingDataAdminLink', () => {
  it('opens the add dialog of the Daten tab on the rectangle with the feature of the router', () => {
    expect(routingDataAdminLink([[47.1, 11.1]], 'badrouter')).toBe(
      `${GEODATA_ADMIN_PATH}&add=bbox&bbox=10.9,46.9,11.3,47.3&features=routing_badrouter`,
    )
    expect(routingDataAdminLink([[47.1, 11.1]], 'brouter')).toBe(
      `${GEODATA_ADMIN_PATH}&add=bbox&bbox=10.9,46.9,11.3,47.3&features=routing_brouter`,
    )
  })

  it('names features the Daten tab reads', () => {
    const link = routingDataAdminLink([[47.1, 11.1]], 'brouter') ?? ''
    const params = new URLSearchParams(link.slice(link.indexOf('?')))
    expect(params.get(PREFILL_ADD_PARAM)).toBe('bbox')
    expect(parseFeaturesParam(params.get(PREFILL_FEATURES_PARAM))).toEqual(['routing_brouter'])
  })

  it('is null when no rectangle results', () => {
    expect(routingDataAdminLink([], 'badrouter')).toBeNull()
  })
})
