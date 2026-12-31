import { describe, expect, it } from 'vitest'
import { countsInRanking, fmtTimeGap, overallStanding, ownStanding } from './segmentEffortPlaces'

const effort = (elapsed: number, ownBest?: number, rank?: number) => ({
  elapsed_time_s: elapsed,
  own_best_time_s: ownBest,
  personal_rank: rank,
})
const comparison = (best: number, people: number, place?: number) => ({
  effort_id: 'e',
  best_time_s: best,
  participant_count: people,
  place,
})

describe('own standing', () => {
  it('marks the three fastest own times and gives the gap to the best except at the best itself', () => {
    expect(ownStanding(effort(48, 48, 1))).toEqual({ rank: 1 })
    expect(ownStanding(effort(50, 48, 2))).toEqual({ rank: 2, gapS: 2 })
    expect(ownStanding(effort(50, 48, 3))).toEqual({ rank: 3, gapS: 2 })
    expect(ownStanding(effort(55, 48))).toEqual({ gapS: 7 })
  })

  it('gives a later equal time the gap zero', () => {
    expect(ownStanding(effort(48, 48, 2))).toEqual({ rank: 2, gapS: 0 })
  })

  it('never shows the stored ranks of a row without an own best time', () => {
    const stored = effort(48, undefined, 1)
    expect(countsInRanking(stored)).toBe(false)
    expect(ownStanding(stored)).toBeNull()
    expect(overallStanding(stored, comparison(48, 2, 1))).toBeNull()
  })
})

describe('overall standing', () => {
  it('names the record with its place', () => {
    expect(overallStanding(effort(48, 48, 1), comparison(48, 2, 1))).toEqual({
      record: true,
      gapS: 0,
      place: 1,
      participants: 2,
    })
  })

  it('gives the gap without a place to a time that is not the entry of its rider', () => {
    expect(overallStanding(effort(50, 48, 2), comparison(48, 2))).toEqual({
      record: false,
      gapS: 2,
      place: undefined,
      participants: 2,
    })
  })

  it('gives a negative gap and neither place nor record to a faster time that does not count among everyone', () => {
    const standing = overallStanding(effort(45, 45, 1), comparison(46, 2))
    expect(standing).toMatchObject({ record: false, gapS: -1 })
    expect(standing?.place).toBeUndefined()
  })

  it('gives an equal time of a later rider the gap zero and its own place', () => {
    expect(overallStanding(effort(48, 48, 1), comparison(48, 2, 2))).toMatchObject({ record: false, gapS: 0, place: 2 })
  })

  it('has nothing without an entry of the comparison or on a hidden segment', () => {
    expect(overallStanding(effort(48, 48, 1), undefined)).toBeNull()
    expect(overallStanding({ ...effort(48, 48, 1), segment_hidden: true }, comparison(48, 2, 1))).toBeNull()
  })
})

describe('time gap', () => {
  it('carries its sign', () => {
    expect(fmtTimeGap(2)).toBe('+0:02')
    expect(fmtTimeGap(0)).toBe('+0:00')
    expect(fmtTimeGap(-1)).toBe('−0:01')
    expect(fmtTimeGap(3723)).toBe('+1:02:03')
  })
})
