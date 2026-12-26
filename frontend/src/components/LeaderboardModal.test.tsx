import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { Segment } from '@/api/segments'
import { LeaderboardModal } from './LeaderboardModal'

const leaderboardMock = vi.hoisted(() => vi.fn().mockResolvedValue([]))
vi.mock('@/api/segments', () => ({ fetchSegmentLeaderboard: leaderboardMock }))

function show(segment: Segment) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <LeaderboardModal
        segmentId={segment.id}
        segmentName={segment.name}
        segment={segment}
        onClose={vi.fn()}
        dateLocale="de-DE"
      />
    </QueryClientProvider>,
  )
}

describe('LeaderboardModal', () => {
  it('passes version and equivalence scope to leaderboard requests', async () => {
    show({
      id: 'seg-versioned',
      name: 'Versioniertes Segment',
      sport_group: 'bike',
      segment_type: 'trail',
      segment_type_meta: {},
      effort_count: 1,
      athlete_count: 1,
      ridden_count: 1,
      is_favorite: false,
      visibility: 'public',
      created_by: 'user-1',
      created_at: '2026-05-07T00:00:00Z',
      bidirectional: true,
      segment_version_id: 'version-2',
      leaderboard_equivalence_group_id: 'equiv-1',
    })

    await waitFor(() => {
      expect(leaderboardMock).toHaveBeenCalledWith(
        'seg-versioned',
        expect.objectContaining({
          scope: 'current_version',
          version_id: 'version-2',
        }),
      )
    })

    fireEvent.change(screen.getByLabelText('Bestenlisten-Bereich'), { target: { value: 'equivalence_group' } })

    await waitFor(() => {
      expect(leaderboardMock).toHaveBeenLastCalledWith(
        'seg-versioned',
        expect.objectContaining({
          scope: 'equivalence_group',
          leaderboard_equivalence_group_id: 'equiv-1',
        }),
      )
    })
  })

  it('does not offer reverse leaderboard direction for checkpoint courses', async () => {
    show({
      id: 'checkpoint-leaderboard',
      name: 'Checkpoint-Bestenliste',
      sport_group: 'bike',
      segment_type: 'standard',
      segment_type_meta: {},
      effort_count: 1,
      athlete_count: 1,
      ridden_count: 1,
      is_favorite: false,
      visibility: 'public',
      created_by: 'user-1',
      created_at: '2026-05-22T00:00:00Z',
      bidirectional: false,
      course_kind: 'checkpoint_sequence',
      control_summary: { control_count: 2, required_control_count: 2, primitive_kinds: ['point'] },
    })

    expect(screen.getAllByRole('button', { name: 'Alle' }).length).toBeGreaterThan(0)
    expect(screen.getByRole('button', { name: '→' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '←' })).not.toBeInTheDocument()
  })
})
