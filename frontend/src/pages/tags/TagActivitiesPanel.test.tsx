import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { fetchTagActivities, unassignActivitiesFromTag, type Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import { TagActivitiesPanel } from './TagActivitiesPanel'

vi.mock('@/api/tags', () => ({ fetchTagActivities: vi.fn(), unassignActivitiesFromTag: vi.fn(async () => undefined) }))

it('names each remove button after its activity and removes the tag from it', async () => {
  await i18n.changeLanguage('en')
  vi.mocked(fetchTagActivities).mockResolvedValue([
    { id: 'act-1', title: 'Synthetic ride', sport_type: 'cycling' },
    { id: 'act-2', title: 'Synthetic run', sport_type: 'running' },
  ] as Awaited<ReturnType<typeof fetchTagActivities>>)
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <table>
          <tbody>
            <TagActivitiesPanel tag={{ id: 'tag-1', name: 'Synthetic tag' } as Tag} onClose={vi.fn()} />
          </tbody>
        </table>
      </MemoryRouter>
    </QueryClientProvider>,
  )

  const button = await screen.findByRole('button', { name: 'Remove from tag Synthetic run' })
  expect(button).toHaveClass('focus-visible:opacity-100', 'pointer-coarse:enabled:opacity-100')
  fireEvent.click(button)
  await waitFor(() => expect(unassignActivitiesFromTag).toHaveBeenCalledWith('tag-1', ['act-2']))
})
