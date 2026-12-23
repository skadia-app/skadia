import { describe, expect, it } from 'vitest'
import {
  completeSportTuple,
  isSelectableSportConflictSource,
  sportConflictModifiers,
  sportConflictSourcePayload,
  sportConflictSourceTuple,
  sportConflictSources,
  sportConflictTupleLabel,
  sportConflictTuplesEqual,
  type SportConflictSourceTuple,
} from '../sportConflict'

const tuple = (overrides: Partial<SportConflictSourceTuple>): SportConflictSourceTuple => ({
  sportType: 'cycling',
  subType: '',
  isElectric: false,
  isIndoor: false,
  isVirtual: false,
  ...overrides,
})

describe('sport conflict tuples', () => {
  it('completes a sport with its default modifiers and false for the rest', () => {
    expect(completeSportTuple('cycling', 'mountain')).toEqual(tuple({ subType: 'mountain' }))
    expect(completeSportTuple('running', 'treadmill')).toEqual(
      tuple({ sportType: 'running', subType: 'treadmill', isIndoor: true }),
    )
  })

  it('offers the modifiers that apply to the sport and those that are on', () => {
    const fields = (value: SportConflictSourceTuple) => sportConflictModifiers(value, 'en').map(m => m.field)
    expect(fields(tuple({ subType: 'mountain' }))).toContain('isElectric')
    expect(fields(tuple({ sportType: 'running' }))).not.toContain('isElectric')
    expect(fields(tuple({ sportType: 'running', isElectric: true }))).toContain('isElectric')
  })

  it('reads both source tuples from conflict metadata, treating absent modifiers as false', () => {
    expect(
      sportConflictSources({
        platform_sport: 'cycling',
        platform_sub_type: 'mountain',
        platform_is_electric: true,
        file_sport: 'cycling',
      }),
    ).toEqual({
      platform: tuple({ subType: 'mountain', isElectric: true }),
      file: tuple({}),
    })
    expect(sportConflictSources({ platform_sport: 'cycling' })).toBeNull()
    expect(sportConflictSources(null)).toBeNull()
  })

  it('compares subtype and modifiers, not only the sport type', () => {
    expect(sportConflictTuplesEqual(tuple({}), tuple({}))).toBe(true)
    expect(sportConflictTuplesEqual(tuple({ subType: 'generic' }), tuple({}))).toBe(true)
    expect(sportConflictTuplesEqual(tuple({ subType: 'road' }), tuple({ subType: 'mountain' }))).toBe(false)
    expect(sportConflictTuplesEqual(tuple({ isElectric: true }), tuple({}))).toBe(false)
    expect(sportConflictTuplesEqual(tuple({ isVirtual: true }), tuple({}))).toBe(false)
    expect(sportConflictTuplesEqual(tuple({ sportType: 'running' }), tuple({}))).toBe(false)
  })

  it('applies taxonomy modifier defaults to the source tuples', () => {
    const sources = sportConflictSources({
      platform_sport: 'running',
      platform_sub_type: 'treadmill',
      file_sport: 'running',
      file_sub_type: 'street',
    })
    expect(sources?.platform.isIndoor).toBe(true)
    expect(sources?.file.isIndoor).toBe(false)
    expect(sportConflictTupleLabel(sources!.platform, 'en')).toContain('Indoor')
    expect(sportConflictTupleLabel(sources!.file, 'en')).not.toContain('Indoor')
  })

  it('submits the effective modifiers shown in the label', () => {
    // Both sources report no indoor flag; the treadmill default still applies.
    const treadmill = sportConflictSourceTuple(
      { platform_sport: 'running', platform_sub_type: 'treadmill', platform_is_indoor: false },
      'platform',
    )!
    expect(sportConflictSourcePayload(treadmill)).toEqual({
      sport_type: 'running',
      sub_type: 'treadmill',
      is_electric: false,
      is_indoor: true,
      is_virtual: false,
    })

    // Only the other side is indoor: the chosen outdoor tuple clears it explicitly.
    const street = sportConflictSourceTuple({ file_sport: 'running', file_sub_type: 'street' }, 'file')!
    expect(sportConflictSourcePayload(street)).toEqual({
      sport_type: 'running',
      sub_type: 'street',
      is_electric: false,
      is_indoor: false,
      is_virtual: false,
    })
  })

  it('submits the reported modifiers of the chosen tuple', () => {
    expect(sportConflictSourcePayload(tuple({ subType: 'mountain', isElectric: true }))).toEqual({
      sport_type: 'cycling',
      sub_type: 'mountain',
      is_electric: true,
      is_indoor: false,
      is_virtual: false,
    })
  })

  it('reads a single side of legacy metadata', () => {
    expect(sportConflictSourceTuple({ platform_sport: 'cycling' }, 'platform')).toEqual(tuple({}))
    expect(sportConflictSourceTuple({ platform_sport: 'cycling' }, 'file')).toBeNull()
  })

  it('omits an empty subtype', () => {
    expect(sportConflictSourcePayload(tuple({ sportType: 'running' })).sub_type).toBeUndefined()
  })

  it('flags source tuples the resolve endpoint rejects', () => {
    expect(isSelectableSportConflictSource(tuple({ subType: 'road' }))).toBe(true)
    expect(isSelectableSportConflictSource(tuple({ sportType: 'training' }))).toBe(false)
    expect(isSelectableSportConflictSource(tuple({ sportType: 'training', subType: 'flexibility_training' }))).toBe(
      true,
    )
  })
})
