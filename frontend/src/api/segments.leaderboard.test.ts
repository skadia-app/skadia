import { expect, it, vi } from 'vitest'
import { fetchSegmentLeaderboard } from './segments'

const { client } = vi.hoisted(() => ({ client: vi.fn() }))
vi.mock('./client', () => ({ apiClient: client }))

it('sends the chosen leaderboard and leaves out what is not set', async () => {
  await fetchSegmentLeaderboard('seg', {
    sport_type: 'cycling',
    is_reverse: false,
    only_mine: false,
    from: '2026-12-01',
    to: '',
    sub_type: 'generic',
    electric_mode: undefined,
  })
  expect(client).toHaveBeenLastCalledWith(
    '/segments/seg/leaderboard?sport_type=cycling&is_reverse=false&from=2026-12-01&sub_type=generic',
  )
  await fetchSegmentLeaderboard('seg', true, true)
  expect(client).toHaveBeenLastCalledWith('/segments/seg/leaderboard?is_reverse=true&only_mine=true')
})
