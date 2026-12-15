import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { deleteTagZone, fetchTags, updateTag, upsertTagZone, type Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import TagsPage from './TagsPage'

vi.mock('@/api/tags', async () => ({
  fetchTags: vi.fn(async () => []),
  createTag: vi.fn(),
  updateTag: vi.fn(),
  deleteTag: vi.fn(),
  mergeTags: vi.fn(),
  fetchTagActivities: vi.fn(async () => []),
  unassignActivitiesFromTag: vi.fn(),
  upsertTagZone: vi.fn(),
  deleteTagZone: vi.fn(),
  deleteOrphanTag: vi.fn(),
  seedDefaultTags: vi.fn(async () => ({ created: 0 })),
}))

vi.mock('maplibre-gl', () => {
  const api = { Map: vi.fn(), Marker: vi.fn() }
  return { ...api, default: api }
})

vi.mock('@/components/ZoneEditor', () => ({ default: () => null }))

vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal: vi.fn() }) }))

function makeTag(overrides: Partial<Tag>): Tag {
  return {
    id: 'tag-1',
    name: 'Tag',
    category: 'custom',
    color: '#6366f1',
    text_color: '#ffffff',
    description: '',
    is_system: false,
    system_code: null,
    is_auto: false,
    conditions: null,
    conditions_logic: 'and',
    condition_groups: null,
    activity_count: 0,
    created_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

function renderTagsPage(initialEntry = '/workshop/tags') {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60_000 }, mutations: { retry: false } },
  })
  const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
  const rendered = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <TagsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return { ...rendered, queryClient, invalidateSpy }
}

function invalidatedRoots(invalidateSpy: { mock: { calls: unknown[][] } }): string[] {
  return invalidateSpy.mock.calls.map(call => {
    const arg = call[0] as { queryKey?: unknown[] } | undefined
    return String(arg?.queryKey?.[0] ?? '')
  })
}

describe('TagsPage tag lifecycle flows', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    Element.prototype.scrollIntoView = vi.fn()
    vi.clearAllMocks()
  })

  it('locks system tag name, category, and location while sending only presentation fields and explicit empty description when cleared', async () => {
    const sysTag = makeTag({
      id: 'sys-race',
      name: 'Wettkampf',
      category: 'system',
      is_system: true,
      system_code: 'race',
      description: 'Initial desc',
      color: '#dc2626',
      lat: 48.1,
      lng: 11.5,
    })
    vi.mocked(fetchTags).mockResolvedValue([sysTag])
    vi.mocked(updateTag).mockResolvedValue({ ...sysTag, description: '' })

    const { invalidateSpy } = renderTagsPage()

    expect(await screen.findByText('Race')).toBeInTheDocument()
    expect(screen.queryByTitle('Delete')).toBeNull()

    fireEvent.click(screen.getByTitle('Edit'))

    const nameInput = await screen.findByDisplayValue('Race')
    expect(nameInput).toBeDisabled()
    expect(
      screen.getByText('System tag names are locked and cannot be changed. Color and description remain editable.'),
    ).toBeInTheDocument()
    expect(screen.queryByText('Location')).toBeNull()
    expect(screen.queryByPlaceholderText('e.g. 47.3769')).toBeNull()

    const descInput = screen.getByPlaceholderText('Optional description')
    fireEvent.change(descInput, { target: { value: '   ' } })

    fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(updateTag).toHaveBeenCalledTimes(1))
    const [updatedId, payload] = vi.mocked(updateTag).mock.calls[0]
    expect(updatedId).toBe('sys-race')
    expect(payload).toEqual({
      color: '#dc2626',
      text_color: '#ffffff',
      description: '',
    })
    expect(payload).not.toHaveProperty('name')
    expect(payload).not.toHaveProperty('lat')
    expect(payload).not.toHaveProperty('lng')
    expect(upsertTagZone).not.toHaveBeenCalled()
    expect(deleteTagZone).not.toHaveBeenCalled()

    expect(invalidatedRoots(invalidateSpy)).toEqual(
      expect.arrayContaining([
        'tags',
        'tag-activities',
        'activities',
        'activities-infinite',
        'activity',
        'routes',
        'route',
        'automation-rules',
        'rule-preview',
      ]),
    )
  })

  it('isolates unsaved edits when switching directly from Tag A to Tag B', async () => {
    const tagA = makeTag({ id: 'tag-a', name: 'Tag Alpha', description: 'Alpha desc', color: '#3b82f6' })
    const tagB = makeTag({ id: 'tag-b', name: 'Tag Beta', description: 'Beta desc', color: '#10b981' })
    vi.mocked(fetchTags).mockResolvedValue([tagA, tagB])
    vi.mocked(updateTag).mockResolvedValue(tagB)

    renderTagsPage()

    const table = await screen.findByRole('table')
    expect(within(table).getByText('Tag Alpha')).toBeInTheDocument()
    const editButtons = screen.getAllByTitle('Edit')
    fireEvent.click(editButtons[0])

    expect(await screen.findByDisplayValue('Tag Alpha')).toBeInTheDocument()
    fireEvent.change(screen.getByDisplayValue('Tag Alpha'), { target: { value: 'Dirty Alpha Name' } })
    fireEvent.change(screen.getByDisplayValue('Alpha desc'), { target: { value: 'Dirty Alpha Desc' } })

    // Switch directly to Tag B without saving or cancelling Tag A.
    fireEvent.click(editButtons[1])

    expect(await screen.findByDisplayValue('Tag Beta')).toBeInTheDocument()
    expect(screen.getByDisplayValue('Beta desc')).toBeInTheDocument()
    expect(screen.queryByDisplayValue('Dirty Alpha Name')).toBeNull()
    expect(screen.queryByDisplayValue('Dirty Alpha Desc')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(updateTag).toHaveBeenCalledTimes(1))
    expect(updateTag).toHaveBeenCalledWith(
      'tag-b',
      expect.objectContaining({
        name: 'Tag Beta',
        description: 'Beta desc',
      }),
    )
  })
})
