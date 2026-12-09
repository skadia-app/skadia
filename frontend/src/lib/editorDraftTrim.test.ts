import { describe, expect, it } from 'vitest'
import { ApiError } from '@/api/client'
import {
  draftTrimIndices,
  isTrimOutsideSplitError,
  isTrimStateChangedError,
  splitWindowIndexBounds,
} from './editorDraftTrim'

const points = Array.from({ length: 10 }, (_, i) => ({
  time: new Date(Date.UTC(2021, 5, 13, 7, 0, i * 10, 500)).toISOString().replace('Z', '250Z'),
}))
const at = (i: number) => new Date(Date.parse(points[i].time)).toISOString()

describe('draftTrimIndices', () => {
  it('returns null without a trim', () => {
    expect(draftTrimIndices([{ type: 'hr_spike_smooth' }], points)).toBeNull()
  })

  it('maps millisecond bounds to the picked points', () => {
    const edits = [
      { type: 'trim_start', timestamp: at(2) },
      { type: 'trim_end', timestamp: at(7) },
    ]
    expect(draftTrimIndices(edits, points)).toEqual({ start: 2, end: 7 })
  })

  it('keeps an open side at the recording edge', () => {
    expect(draftTrimIndices([{ type: 'trim_end', timestamp: at(5) }], points)).toEqual({ start: 0, end: 5 })
  })

  it('lets later entries win and crop narrow', () => {
    const edits = [
      { type: 'trim_end', timestamp: at(8) },
      { type: 'trim_end', timestamp: at(6) },
      { type: 'crop', from_utc: at(1), to_utc: at(7) },
    ]
    expect(draftTrimIndices(edits, points)).toEqual({ start: 1, end: 6 })
  })

  it('returns null for a window without two points', () => {
    expect(draftTrimIndices([{ type: 'trim_start', timestamp: at(9) }], points)).toBeNull()
  })
})

describe('splitWindowIndexBounds', () => {
  it('allows the whole recording without a split', () => {
    expect(splitWindowIndexBounds(undefined, points)).toEqual({ min: 0, max: 9 })
  })

  it('ends the sliders of part 1 at the split', () => {
    // Split at the 6th point: part 1 keeps the points up to and including it.
    expect(splitWindowIndexBounds({ to: points[5].time }, points)).toEqual({ min: 0, max: 5 })
  })

  it('starts the sliders of part 2 at the split', () => {
    expect(splitWindowIndexBounds({ from: points[5].time }, points)).toEqual({ min: 5, max: 9 })
  })
})

describe('isTrimOutsideSplitError', () => {
  it('recognises the coded 400 response', () => {
    expect(isTrimOutsideSplitError(new ApiError(400, '', { code: 'trim_outside_split' }))).toBe(true)
  })

  it('ignores other errors', () => {
    expect(isTrimOutsideSplitError(new ApiError(400, '', { code: 'trim_outside_window' }))).toBe(false)
    expect(isTrimOutsideSplitError(new ApiError(500, ''))).toBe(false)
    expect(isTrimOutsideSplitError(new Error('x'))).toBe(false)
  })
})

describe('isTrimStateChangedError', () => {
  it('recognises the coded 409 response', () => {
    expect(isTrimStateChangedError(new ApiError(409, '', { code: 'trim_state_changed' }))).toBe(true)
  })

  it('ignores other errors', () => {
    expect(isTrimStateChangedError(new ApiError(409, '', { code: 'split_in_progress' }))).toBe(false)
    expect(isTrimStateChangedError(new ApiError(400, '', { code: 'trim_state_changed' }))).toBe(false)
    expect(isTrimStateChangedError(new ApiError(500, ''))).toBe(false)
    expect(isTrimStateChangedError(new Error('x'))).toBe(false)
  })
})
