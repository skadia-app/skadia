import { describe, expect, it } from 'vitest'
import { legacyId, parseLegacyId } from './legacyReference'

describe('identities of records taken over', () => {
  it.each([
    ['legacy:check', { kind: 'gear_service_intervals', id: 'check' }],
    ['legacy:gear:bike', { kind: 'gear', id: 'bike' }],
    ['legacy:gear_components:chain', { kind: 'gear_components', id: 'chain' }],
    ['legacy:gear_service_events:wash', { kind: 'gear_service_events', id: 'wash' }],
  ])('reads and writes %s', (id, reference) => {
    expect(parseLegacyId(id)).toEqual(reference)
    expect(legacyId(reference)).toBe(id)
  })

  it.each(['operation', 'legacy:', 'legacy:gear:', 'legacy:unknown:x', 'legacy:gear:a:b'])('rejects %s', id => {
    expect(parseLegacyId(id)).toBeUndefined()
  })
})
