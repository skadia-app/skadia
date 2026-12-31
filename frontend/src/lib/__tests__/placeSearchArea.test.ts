import { describe, expect, it } from 'vitest'
import type { PlaceSearchResult } from '@/hooks/usePlaceSearch'
import { placeAreaLine, placeSearchZoom } from '@/lib/placeSearchArea'

const base = { lat: 0, lng: 0 }

describe('placeAreaLine', () => {
  it('lists the area parts and leaves out the country of the reference point', () => {
    const r: PlaceSearchResult = {
      ...base,
      name: 'Example Street',
      type: 'street',
      area: {
        locality: 'Exampledorf',
        municipality: 'Examplestadt',
        district: 'Example County',
        state: 'Example State',
        country_code: 'DE',
      },
    }
    expect(placeAreaLine(r, 'DE', 'en-US')).toBe('Exampledorf · Examplestadt · Example County · Example State')
    expect(placeAreaLine(r, 'AT', 'en-US')).toBe(
      'Exampledorf · Examplestadt · Example County · Example State · Germany',
    )
  })

  it('drops parts equal to the name or to the part before', () => {
    const r: PlaceSearchResult = {
      ...base,
      name: 'Exampletown',
      type: 'settlement',
      area: { municipality: 'Exampletown', district: 'Example County', state: 'Example County', country_code: 'IT' },
    }
    expect(placeAreaLine(r, 'IT', 'en-US')).toBe('Example County')
  })

  it('puts the postcode before the place and the street address first', () => {
    const r: PlaceSearchResult = {
      ...base,
      name: 'Example Hall',
      type: 'address',
      source: 'external',
      area: {
        street: 'Example Street',
        housenumber: '4',
        postcode: '12345',
        municipality: 'Examplestadt',
        country_code: 'DE',
      },
    }
    expect(placeAreaLine(r, 'DE', 'en-US')).toBe('Example Street 4 · 12345 Examplestadt')
  })

  it('drops a place repeated after the postcode', () => {
    const r: PlaceSearchResult = {
      ...base,
      name: 'Example Street 4',
      type: 'address',
      area: { postcode: '12345', locality: 'Examplestadt', municipality: 'Examplestadt', country_code: 'DE' },
    }
    expect(placeAreaLine(r, 'DE', 'en-US')).toBe('12345 Examplestadt')
  })

  it('falls back to the country name the server sent', () => {
    const r: PlaceSearchResult = { ...base, name: 'Place', type: 'settlement', area: { country: 'Exampleland' } }
    expect(placeAreaLine(r, undefined, 'en-US')).toBe('Exampleland')
    expect(placeAreaLine({ ...r, area: { country_code: '?', country: 'Exampleland' } }, undefined, 'en-US')).toBe(
      'Exampleland',
    )
    expect(placeAreaLine({ ...base, name: 'Place', type: 'settlement' }, 'DE', 'en-US')).toBe('')
  })
})

describe('placeSearchZoom', () => {
  it('zooms closer for addresses and streets', () => {
    expect(placeSearchZoom({ ...base, name: 'a', type: 'address' }, 14)).toBe(17)
    expect(placeSearchZoom({ ...base, name: 'a', type: 'street' }, 14)).toBe(16)
    expect(placeSearchZoom({ ...base, name: 'a', type: 'settlement' }, 15)).toBe(15)
  })
})
