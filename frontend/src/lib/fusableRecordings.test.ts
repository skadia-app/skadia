import { expect, it } from 'vitest'
import { fusableRecordings } from './fusableRecordings'

it('leaves out used recordings and takes one without a count as unused', () => {
  const fromPreviousVersion: { fusion_source_count?: number } = {}
  const unused = { fusion_source_count: 0 }
  expect(fusableRecordings([fromPreviousVersion, { fusion_source_count: 1 }, unused])).toEqual([
    fromPreviousVersion,
    unused,
  ])
  expect(fusableRecordings([fromPreviousVersion, { fusion_source_count: 2 }])).toEqual([])
})
