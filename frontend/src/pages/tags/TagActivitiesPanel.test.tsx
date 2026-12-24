import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { fetchTagActivities, unassignActivitiesFromTag, type Tag, type TagActivity } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import { TagActivitiesPanel } from './TagActivitiesPanel'

vi.mock('@/api/tags', () => ({ fetchTagActivities: vi.fn(), unassignActivitiesFromTag: vi.fn(async () => undefined) }))

function renderPanel(activities: Partial<TagActivity>[], activityCount: number) {
  vi.mocked(fetchTagActivities).mockResolvedValue(activities as TagActivity[])
  const tag = { id: 'tag-1', name: 'Synthetic tag', activity_count: activityCount } as Tag
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <table>
          <tbody>
            <TagActivitiesPanel tag={tag} onClose={vi.fn()} />
          </tbody>
        </table>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
})

it('names each remove button after its activity and removes the tag from it', async () => {
  renderPanel(
    [
      { id: 'act-1', title: 'Synthetic ride', sport_type: 'cycling', tagged_activity_ids: ['act-1'] },
      { id: 'act-2', title: 'Synthetic run', sport_type: 'running', tagged_activity_ids: ['act-2'] },
    ],
    2,
  )

  const button = await screen.findByRole('button', { name: 'Remove from tag Synthetic run' })
  expect(button).toHaveClass('focus-visible:opacity-100', 'pointer-coarse:enabled:opacity-100')
  fireEvent.click(button)
  await waitFor(() => expect(unassignActivitiesFromTag).toHaveBeenCalledWith('tag-1', ['act-2']))
})

it('removes the tag from every recording that carries it', async () => {
  // Only the second device and a part have the tag, not the activity of the row.
  renderPanel(
    [{ id: 'act-1', title: 'Synthetic ride', sport_type: 'cycling', tagged_activity_ids: ['device-2', 'part-1'] }],
    1,
  )

  const button = await screen.findByRole('button', {
    name: 'Remove tag from all recordings of this activity Synthetic ride',
  })
  expect(button).toHaveAttribute('title', 'Remove tag from all recordings of this activity')
  fireEvent.click(button)
  await waitFor(() => expect(unassignActivitiesFromTag).toHaveBeenCalledWith('tag-1', ['device-2', 'part-1']))
})

it('reads the list again if the removal reports an error', async () => {
  // The server removes the tag first and also reports what fails afterwards.
  vi.mocked(unassignActivitiesFromTag).mockRejectedValueOnce(new Error('activities unassigned, but an update failed'))
  renderPanel([{ id: 'act-1', title: 'Synthetic ride', sport_type: 'cycling', tagged_activity_ids: ['act-1'] }], 1)

  fireEvent.click(await screen.findByRole('button', { name: 'Remove from tag Synthetic ride' }))
  await waitFor(() => expect(fetchTagActivities).toHaveBeenCalledTimes(2))
})

it('does not call a short list limited while the number at the tag is older', async () => {
  renderPanel([{ id: 'act-1', title: 'Synthetic ride', sport_type: 'cycling', tagged_activity_ids: ['act-1'] }], 2)

  await screen.findByRole('link', { name: 'Synthetic ride' })
  expect(screen.queryByText('1 of 2 activities')).toBeNull()
})

it.each([
  [51, true],
  [50, false],
])('says how many of %i activities are shown', async (count, limited) => {
  renderPanel(
    Array.from({ length: 50 }, (_, i) => ({
      id: `act-${i}`,
      title: `Ride ${i}`,
      sport_type: 'cycling',
      tagged_activity_ids: [`act-${i}`],
    })),
    count,
  )

  await screen.findByRole('link', { name: 'Ride 49' })
  expect(Boolean(screen.queryByText(`50 of ${count} activities`))).toBe(limited)
  expect(screen.getByRole('link', { name: 'Show in the activity list' })).toHaveAttribute(
    'href',
    '/activities?include_tags=tag-1',
  )
})
