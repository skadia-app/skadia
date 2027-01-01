import { act, renderHook } from '@testing-library/react'
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import type { SegmentVersions } from '@/api/segments'
import type { OwnTime } from '@/lib/segmentSelection'
import { useSegmentSelection, type SegmentSelectionInput } from './useSegmentSelection'

const segment = { id: 'segment-1', segment_type: 'standard', visibility: 'public' } as SegmentSelectionInput['segment']

function ride(id: string, is_reverse: boolean, sub_type = 'road'): OwnTime {
  return {
    id,
    activity_id: `ride-${id}`,
    traversal_started_at: '2026-05-10T10:20:00Z',
    started_at: '2026-05-10T10:00:00Z',
    sport_type: 'cycling',
    leaderboard_sport_type: 'cycling',
    sub_type,
    is_reverse,
  }
}
const choices = { sub_types: ['road'], electric: false, non_electric: true }
const versions: SegmentVersions = {
  reference_version_id: 'version',
  versions: [
    {
      id: 'version',
      position: 1,
      valid_from_at: null,
      valid_until_at: null,
      is_current: true,
      leaderboard_group_id: 'now',
    },
  ],
  sports: [
    {
      sport_type: 'cycling',
      sub_types: ['road', 'gravel'],
      groups: [
        {
          leaderboard_group_id: 'now',
          public: { forward: true, reverse: true },
          filters: { public: { forward: choices, reverse: choices } },
        },
      ],
    },
  ],
}
const answer = (...performances: OwnTime[]) => ({ performances, filterable: true })
const loaded: SegmentSelectionInput = {
  segment,
  signedIn: true,
  answers: { versions, performances: answer(ride('a', false), ride('b', false, 'gravel'), ride('c', true)) },
}
const withTimes = (performances: { performances: OwnTime[]; filterable?: boolean } | undefined) => ({
  ...loaded,
  answers: { versions, performances },
})

function start(address: string, input: SegmentSelectionInput = loaded) {
  return renderHook(
    (props: SegmentSelectionInput) => ({
      ...useSegmentSelection(props),
      location: useLocation(),
      navigate: useNavigate(),
    }),
    {
      initialProps: input,
      wrapper: ({ children }) => (
        <MemoryRouter initialEntries={['/list', `/segment${address}`]} initialIndex={1}>
          {children}
        </MemoryRouter>
      ),
    },
  )
}

describe('useSegmentSelection', () => {
  it('stays undecided until both sources have answered and leaves the address alone', () => {
    const { result, rerender } = start('?subtype=gravel', { ...loaded, answers: undefined })
    expect(result.current.resolved).toBeNull()
    act(() => result.current.change({ period: 'today' }))
    expect(result.current.location.search).toBe('?subtype=gravel')
    rerender(loaded)
    expect(result.current.resolved?.selection.subType).toBe('gravel')
    expect(result.current.location.search).toBe('?subtype=gravel')
  })

  it('uses the source that answered when the other one failed', () => {
    const { result } = start('', withTimes(undefined))
    expect(result.current.resolved?.selection).toMatchObject({ sport: 'cycling', tab: 'mine' })
    expect(start('', { ...loaded, answers: {} }).result.current.resolved).toBeNull()
  })

  it('has only the leaderboard for a visitor, and one source is all there is', () => {
    const { result } = start('?tab=mine&sport=curling', { ...withTimes(undefined), signedIn: false })
    expect(result.current.resolved).toMatchObject({
      selection: { tab: 'leaderboard' },
      offer: { tabs: ['leaderboard'] },
    })
    act(() => result.current.change({ period: 'today' }))
    expect(result.current.location.search).toBe('?tab=leaderboard&sport=cycling&direction=forward&period=today')
  })

  it('ends at the last of several choices, and going back leaves the page', () => {
    const { result } = start('')
    act(() => result.current.change({ period: 'today' }))
    act(() => result.current.change({ period: 'thisYear' }))
    expect(result.current.location.search).toBe('?tab=mine&sport=cycling&direction=forward&period=thisYear')
    act(() => result.current.reset())
    expect(result.current.location.search).toBe('?tab=mine&sport=cycling&direction=forward')
    act(() => result.current.navigate(-1))
    expect(result.current.location.pathname).toBe('/list')
  })

  it('stays with the same rides when the segment is reversed, and the address follows', () => {
    const { result, rerender } = start('')
    act(() => result.current.change({ direction: 'reverse' }))
    const reversed = answer(ride('a', true), ride('b', true, 'gravel'), ride('c', false))
    rerender(withTimes(reversed))
    expect(result.current.resolved?.selection.direction).toBe('forward')
    expect(result.current.location.search).toBe('?tab=mine&sport=cycling&direction=forward')
    // And back again.
    rerender(loaded)
    expect(result.current.resolved?.selection.direction).toBe('reverse')
    expect(result.current.location.search).toContain('direction=reverse')
    act(() => result.current.change({ direction: 'forward' }))
    expect(result.current.resolved?.selection.direction).toBe('forward')
  })

  it('stays in the direction of a link without own rides there', () => {
    const { result, rerender } = start('?sport=cycling&direction=reverse', withTimes(answer()))
    rerender(withTimes(answer()))
    expect(result.current.resolved?.selection.direction).toBe('reverse')
    expect(result.current.location.search).toBe('?sport=cycling&direction=reverse')
  })

  it('offers no filters once a server has ignored them', () => {
    const old = { performances: loaded.answers!.performances!.performances }
    expect(start('?subtype=gravel', withTimes(old)).result.current.resolved).toMatchObject({
      filterCount: 0,
      offer: { subTypes: [] },
    })

    const { result, rerender } = start('?subtype=gravel')
    expect(result.current.resolved?.filterCount).toBe(1)
    act(() => result.current.dropFilters())
    expect(result.current.resolved?.filterCount).toBe(0)
    rerender(withTimes(answer(...old.performances)))
    expect(result.current.resolved?.filterCount).toBe(0)
  })
})
