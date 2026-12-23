import { describe, expect, it } from 'vitest'
import {
  brandModelName,
  identityCodeProblem,
  identityCodesFor,
  lastModelYear,
  validGtin,
  withIdentityCode,
} from './identityCodes'

describe('identity codes', () => {
  it('accepts trade item numbers of every length only with a matching check digit', () => {
    for (const valid of ['96385074', '036000291452', '4006381333931', '10012345678902'])
      expect(validGtin(valid)).toBe(true)
    for (const invalid of ['4006381333932', '1234567', '123456789', '40063813339311', '400638133393a', ''])
      expect(validGtin(invalid)).toBe(false)
  })

  it('checks each code as the server does and lets an empty value clear it', () => {
    const now = new Date('2026-12-19T12:00:00Z')
    expect(identityCodeProblem('gtin', '4006381333931')).toBeUndefined()
    expect(identityCodeProblem('gtin', '4006381333932')).toBe('gtin')
    expect(identityCodeProblem('manufacturer_part_number', 'CN-HG901-116')).toBeUndefined()
    expect(identityCodeProblem('manufacturer_part_number', 'x'.repeat(65))).toBe('partNumber')
    expect(identityCodeProblem('model_year', 2027, now)).toBeUndefined()
    expect(identityCodeProblem('model_year', 2028, now)).toBe('modelYear')
    expect(identityCodeProblem('model_year', 1899, now)).toBe('modelYear')
    expect(identityCodeProblem('model_year', '2020', now)).toBe('modelYear')
    expect(identityCodeProblem('gtin', '')).toBeUndefined()
    expect(lastModelYear(now)).toBe(2027)
  })

  it('stores the model year as a number and removes cleared codes', () => {
    expect(withIdentityCode({ size: 'M' }, 'model_year', '2020')).toEqual({ size: 'M', model_year: 2020 })
    expect(withIdentityCode({ model_year: 2020 }, 'model_year', '')).toEqual({})
    expect(withIdentityCode({}, 'gtin', ' 4006381333931 ')).toEqual({ gtin: '4006381333931' })
  })

  it('offers trade item codes for parts and consumables and the model year for equipment', () => {
    expect(identityCodesFor('part')).toEqual(['gtin', 'manufacturer_part_number'])
    expect(identityCodesFor('consumable')).toEqual(['gtin', 'manufacturer_part_number'])
    expect(identityCodesFor('equipment')).toEqual(['model_year'])
  })

  it('names brand and model with the model year in brackets', () => {
    expect(brandModelName({ brand: 'Trailmaker', model: 'Ridge', attributes: { model_year: 2020 } })).toBe(
      'Trailmaker Ridge (2020)',
    )
    expect(brandModelName({ brand: 'Trailmaker', model: 'Ridge' })).toBe('Trailmaker Ridge')
    expect(brandModelName({ attributes: { model_year: 2020 } })).toBe('2020')
    expect(brandModelName({})).toBeUndefined()
    // The journal identity outranks the compatibility columns of the row.
    expect(
      brandModelName({
        brand: 'Old',
        identity: { brand: 'Trailmaker', model: 'Ridge', attributes: { model_year: 2021 } },
      }),
    ).toBe('Trailmaker Ridge (2021)')
  })
})

it('leaves out a brand and model that the name beside it already has', () => {
  const tyre = { brand: 'Trailmaker', model: 'Ridge', attributes: { model_year: 2020 } }
  expect(brandModelName(tyre, 'Trailmaker Ridge 29"')).toBe('2020')
  expect(brandModelName(tyre, 'My ridge')).toBe('Trailmaker (2020)')
  expect(brandModelName({ brand: 'Trailmaker', model: 'Ridge' }, 'Trailmaker Ridge')).toBeUndefined()
})
