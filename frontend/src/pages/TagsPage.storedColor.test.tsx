import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { updateTag, type Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import TagsPage from './TagsPage'

vi.mock('@/api/tags', async () => {
  const tag: Tag = {
    id: 'stored-tag',
    name: 'Stored tag',
    category: 'custom',
    // A value stored before colors were checked.
    color: 'red',
    text_color: '#ffffff',
    description: '',
    is_system: false,
    is_auto: false,
    conditions: null,
    conditions_logic: 'and',
    condition_groups: null,
    activity_count: 0,
    created_at: '2026-01-01T00:00:00Z',
  }
  return {
    fetchTags: vi.fn(async () => [tag]),
    createTag: vi.fn(),
    updateTag: vi.fn(async () => tag),
    deleteTag: vi.fn(),
    mergeTags: vi.fn(),
    fetchTagActivities: vi.fn(),
    unassignActivitiesFromTag: vi.fn(),
    upsertTagZone: vi.fn(),
    deleteTagZone: vi.fn(),
    deleteOrphanTag: vi.fn(),
    seedDefaultTags: vi.fn(async () => ({ created: 0 })),
  }
})

vi.mock('maplibre-gl', () => {
  const api = { Map: vi.fn(), Marker: vi.fn() }
  return { ...api, default: api }
})

vi.mock('@/components/ZoneEditor', () => ({ default: () => null }))

vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal: vi.fn() }) }))

describe('TagsPage with a stored color that is not a hex color', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    Element.prototype.scrollIntoView = vi.fn()
    vi.mocked(updateTag).mockClear()
  })

  it('saves the tag with the default color', async () => {
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={['/workshop/tags?edit=stored-tag']}>
          <TagsPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const saveButtons = await screen.findAllByRole('button', { name: 'Save' })
    const submit = saveButtons.find(b => b.getAttribute('type') === 'submit')
    expect(submit).toBeDefined()
    fireEvent.click(submit!)

    await waitFor(() => expect(updateTag).toHaveBeenCalledTimes(1))
    expect(vi.mocked(updateTag).mock.calls[0][1]).toMatchObject({ color: '#6366F1', text_color: '#ffffff' })
  })
})
