import { expect, it } from 'vitest'
import { isEmptyValue, withoutEmptyValues } from './emptyValue'

it('recognizes a cleared field by its value, not by its unit or its group', () => {
  for (const value of [
    undefined,
    null,
    '',
    [],
    {},
    { value: null, unit: 'kg' },
    { value: '' },
    { reach: { value: null } },
  ])
    expect(isEmptyValue(value)).toBe(true)
  for (const value of [0, false, 'x', ['a'], { value: 0, unit: 'kg' }, { reach: null, stack: 610 }])
    expect(isEmptyValue(value)).toBe(false)
})

it('leaves out empty fields down to the sub-fields and keeps everything else', () => {
  expect(
    withoutEmptyValues({
      color: '',
      tubeless: false,
      max_weight: { value: null, unit: 'kg' },
      width: { value: 28, unit: 'mm' },
      geometry: { reach: { value: null, unit: 'mm' }, stack: 610, fork: { offset: '' } },
      frame: { size: '' },
    }),
  ).toEqual({ tubeless: false, width: { value: 28, unit: 'mm' }, geometry: { stack: 610 } })
})
