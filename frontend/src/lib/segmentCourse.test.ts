import { expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { importReasonLabel, isImportReason } from './importDiagnostics'
import { segmentLine, unwrapSegmentLine, validateSegmentCourse } from './segmentCourse'

it('checks new courses and shows only registered file diagnostics', async () => {
  expect(
    validateSegmentCourse([
      [179.999, 1],
      [-179.999, 1],
    ]),
  ).toBeUndefined()
  expect(
    validateSegmentCourse([
      [1, 1],
      [1, 1.0001],
    ]),
  ).toBe('too_short')
  expect(
    validateSegmentCourse([
      [1, 1],
      [1, 1],
    ]),
  ).toBe('too_few_points')
  expect(
    validateSegmentCourse([
      [1, 1],
      [1, 91],
    ]),
  ).toBe('coordinates')
  expect(validateSegmentCourse(Array(100001).fill([1, 1]))).toBe('too_many_points')
  const diagnostic = 'invalid segment course: too_short'
  expect(isImportReason(diagnostic)).toBe(true)
  expect(isImportReason(diagnostic + ' extra')).toBe(false)
  for (const language of ['de', 'en', 'es', 'fr', 'it']) {
    const t = i18n.getFixedT(language)
    expect(importReasonLabel(diagnostic, t)).toContain('40 m')
  }
})

it('aligns both directions of a course across the date line without heights', () => {
  const current: [number, number][] = [
    [179.99, 1],
    [-179.99, 1],
  ]
  const opposite = segmentLine('{"type":"LineString","coordinates":[[-179.99,1,7],[179.99,1,8]]}')
  expect(unwrapSegmentLine(current)).toEqual([
    [179.99, 1],
    [180.01, 1],
  ])
  expect(unwrapSegmentLine(opposite!, 179.99)).toEqual([
    [180.01, 1],
    [179.99, 1],
  ])
})
