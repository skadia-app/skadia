import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/client'
import { createTag, deleteTagZone, fetchTags, updateTag, upsertTagZone, type Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import TagsPage from './TagsPage'

vi.mock('@/api/tags', async () => ({
  fetchTags: vi.fn(async () => []),
  createTag: vi.fn(),
  updateTag: vi.fn(),
  deleteTag: vi.fn(),
  getTagDeleteImpact: vi.fn(),
  getTagMergePreview: vi.fn(),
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

vi.mock('@/components/ZoneEditor', () => ({
  default: ({ onChange, value }: { onChange: (value: unknown) => void; value: { mode: string } }) => (
    <button
      type="button"
      onClick={() =>
        onChange(
          value.mode === 'circle'
            ? { mode: 'circle', center: [8, 9], radiusM: 250 }
            : {
                mode: 'polygon',
                polygon: {
                  type: 'Polygon',
                  coordinates: [
                    [
                      [4, 5],
                      [6, 5],
                      [4, 7],
                      [4, 5],
                    ],
                  ],
                },
              },
        )
      }
    >
      Set zone
    </button>
  ),
}))
vi.mock('@/hooks/useBaseMapStyle', () => ({ useBaseMapStyle: () => ({ style: null, styleKey: null }) }))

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

describe('TagsPage editor persistence', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    Element.prototype.scrollIntoView = vi.fn()
    vi.clearAllMocks()
  })

  const locatedTag = () =>
    makeTag({
      id: 'zone-tag',
      name: 'Zone tag',
      lat: 5,
      lng: 4,
      zone: {
        id: 'zone-1',
        tag_id: 'zone-tag',
        zone_type: 'circle',
        center: [4, 5],
        radius_m: 100,
        created_at: '2026-01-01T00:00:00Z',
        updated_at: '2026-01-01T00:00:00Z',
      },
    })

  it('creates a trimmed tag without location and closes the form on success', async () => {
    vi.mocked(fetchTags).mockResolvedValue([])
    vi.mocked(createTag).mockResolvedValue(makeTag({ name: 'New tag' }))
    renderTagsPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Create tag' }))
    fireEvent.change(screen.getByPlaceholderText('Tag name'), { target: { value: '  New tag  ' } })
    fireEvent.change(screen.getByPlaceholderText('Optional description'), { target: { value: '  Description  ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create' }))
    await waitFor(() =>
      expect(createTag).toHaveBeenCalledWith({
        name: 'New tag',
        color: '#f97316',
        text_color: '#000000',
        description: 'Description',
        lat: undefined,
        lng: undefined,
      }),
    )
    await waitFor(() => expect(screen.queryByPlaceholderText('Tag name')).toBeNull())
    expect(upsertTagZone).not.toHaveBeenCalled()
  })

  it.each([
    { lat: 0, lng: 4, center: [4, 0] },
    { lat: 5, lng: 0, center: [0, 5] },
    { lat: 0, lng: 0, center: [0, 0] },
  ])('preserves zero coordinates when changing a pin to a radius zone ($lat, $lng)', async ({ lat, lng, center }) => {
    const tag = makeTag({ id: 'pin-tag', lat, lng })
    vi.mocked(fetchTags).mockResolvedValue([tag])
    vi.mocked(updateTag).mockResolvedValue(tag)
    renderTagsPage('/workshop/tags?edit=pin-tag')
    fireEvent.click(await screen.findByRole('button', { name: 'Radius' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(upsertTagZone).toHaveBeenCalledWith(tag.id, {
        zone_type: 'circle',
        center,
        radius_m: 500,
        polygon: undefined,
      }),
    )
  })

  it('updates coordinates before persisting a radius zone', async () => {
    const tag = locatedTag()
    vi.mocked(fetchTags).mockResolvedValue([tag])
    vi.mocked(updateTag).mockResolvedValue(tag)
    renderTagsPage('/workshop/tags?edit=zone-tag')
    fireEvent.click(await screen.findByRole('button', { name: 'Set zone' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(upsertTagZone).toHaveBeenCalledWith(tag.id, {
        zone_type: 'circle',
        center: [8, 9],
        radius_m: 250,
        polygon: undefined,
      }),
    )
    expect(updateTag).toHaveBeenCalledWith(tag.id, expect.objectContaining({ lat: 9, lng: 8 }))
    expect(vi.mocked(updateTag).mock.invocationCallOrder[0]).toBeLessThan(
      vi.mocked(upsertTagZone).mock.invocationCallOrder[0],
    )
    expect(deleteTagZone).not.toHaveBeenCalled()
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Save' })).toBeNull())
  })

  it.each(['Point', 'Location'])('deletes an existing zone when choosing %s', async mode => {
    const tag = locatedTag()
    vi.mocked(fetchTags).mockResolvedValue([tag])
    vi.mocked(updateTag).mockResolvedValue(tag)
    vi.mocked(deleteTagZone).mockResolvedValue(undefined)
    renderTagsPage('/workshop/tags?edit=zone-tag')
    fireEvent.click(await screen.findByRole('button', { name: mode === 'Location' ? /Location/ : mode }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(deleteTagZone).toHaveBeenCalledWith(tag.id))
    expect(updateTag).toHaveBeenCalledWith(
      tag.id,
      expect.objectContaining({
        lat: mode === 'Point' ? 5 : null,
        lng: mode === 'Point' ? 4 : null,
      }),
    )
    expect(upsertTagZone).not.toHaveBeenCalled()
  })

  it.each(['Point', 'Location'])('accepts a missing zone when choosing %s', async mode => {
    const tag = locatedTag()
    vi.mocked(fetchTags).mockResolvedValue([tag])
    vi.mocked(updateTag).mockResolvedValue(tag)
    vi.mocked(deleteTagZone).mockRejectedValueOnce(new ApiError(404, 'tag zone not found'))
    const { invalidateSpy } = renderTagsPage('/workshop/tags?edit=zone-tag')
    await waitFor(() => expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] }))
    invalidateSpy.mockClear()
    fireEvent.click(await screen.findByRole('button', { name: mode === 'Location' ? /Location/ : mode }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Save' })).toBeNull())
    expect(deleteTagZone).toHaveBeenCalledWith(tag.id)
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] })
  })

  describe.each(['Point', 'Location'])('zone deletion when choosing %s', mode => {
    it.each([
      new ApiError(500, 'failed to delete tag zone'),
      new ApiError(403, 'Forbidden'),
      new TypeError('Failed to fetch'),
      new Error('Failure 404 is not a verified HTTP status'),
    ])('retains the editor and supports retry after $message', async error => {
      const tag = locatedTag()
      vi.mocked(fetchTags).mockResolvedValue([tag])
      vi.mocked(updateTag).mockResolvedValue(tag)
      vi.mocked(deleteTagZone).mockRejectedValueOnce(error).mockResolvedValue(undefined)
      const { invalidateSpy } = renderTagsPage('/workshop/tags?edit=zone-tag')
      await waitFor(() => expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] }))
      invalidateSpy.mockClear()
      fireEvent.click(await screen.findByRole('button', { name: mode === 'Location' ? /Location/ : mode }))
      fireEvent.change(screen.getByPlaceholderText('Tag name'), { target: { value: 'Edited zone' } })
      fireEvent.click(screen.getByRole('button', { name: 'Save' }))
      expect(await screen.findByText(`Error: ${error.message}`)).toBeInTheDocument()
      expect(screen.getByPlaceholderText('Tag name')).toHaveValue('Edited zone')
      expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
      expect(invalidateSpy).not.toHaveBeenCalled()

      fireEvent.click(screen.getByRole('button', { name: 'Save' }))
      await waitFor(() => expect(screen.queryByRole('button', { name: 'Save' })).toBeNull())
      expect(deleteTagZone).toHaveBeenCalledTimes(2)
      expect(deleteTagZone).toHaveBeenLastCalledWith(tag.id)
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] })
    })
  })

  it('serializes a polygon and keeps the editor open when zone persistence fails', async () => {
    const tag = locatedTag()
    vi.mocked(fetchTags).mockResolvedValue([tag])
    vi.mocked(updateTag).mockResolvedValue(tag)
    vi.mocked(upsertTagZone).mockRejectedValueOnce(new Error('Zone unavailable'))
    renderTagsPage('/workshop/tags?edit=zone-tag')
    fireEvent.click(await screen.findByRole('button', { name: 'Polygon' }))
    fireEvent.click(screen.getByRole('button', { name: 'Set zone' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Error: Zone unavailable')).toBeInTheDocument()
    expect(upsertTagZone).toHaveBeenCalledWith(tag.id, {
      zone_type: 'polygon',
      center: undefined,
      radius_m: undefined,
      polygon: JSON.stringify({
        type: 'Polygon',
        coordinates: [
          [
            [4, 5],
            [6, 5],
            [4, 7],
            [4, 5],
          ],
        ],
      }),
    })
    expect(updateTag).toHaveBeenCalledWith(tag.id, expect.objectContaining({ lat: 5.5, lng: 4.5 }))
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
  })

  it.each(['Radius', 'Point', 'Location'])('resumes a created tag after zone failure when choosing %s', async mode => {
    const created = locatedTag()
    vi.mocked(fetchTags).mockResolvedValue([])
    vi.mocked(createTag).mockResolvedValue(created)
    vi.mocked(updateTag).mockResolvedValue(created)
    vi.mocked(upsertTagZone).mockRejectedValueOnce(new Error('Zone unavailable')).mockResolvedValue(created.zone!)
    const { invalidateSpy } = renderTagsPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Create tag' }))
    fireEvent.change(screen.getByPlaceholderText('Tag name'), { target: { value: 'Synthetic new zone' } })
    fireEvent.click(screen.getByRole('button', { name: 'Location' }))
    fireEvent.click(screen.getByRole('button', { name: 'Radius' }))
    fireEvent.click(screen.getByRole('button', { name: 'Set zone' }))
    fireEvent.click(screen.getByRole('button', { name: 'Create' }))
    expect(await screen.findByText('Error: Zone unavailable')).toBeInTheDocument()
    expect(screen.getByPlaceholderText('Tag name')).toHaveValue('Synthetic new zone')
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
    invalidateSpy.mockClear()
    fireEvent.change(screen.getByPlaceholderText('Tag name'), { target: { value: 'Synthetic renamed zone' } })
    fireEvent.change(screen.getByPlaceholderText('Optional description'), { target: { value: 'Retry description' } })
    if (mode !== 'Radius')
      fireEvent.click(screen.getByRole('button', { name: mode === 'Location' ? /Location/ : mode }))
    fireEvent.click(screen.getByRole('button', { name: /^(Create|Save)$/ }))
    await waitFor(() => expect(screen.queryByPlaceholderText('Tag name')).toBeNull())
    expect(createTag).toHaveBeenCalledTimes(1)
    expect(updateTag).toHaveBeenCalledWith(
      created.id,
      expect.objectContaining({
        name: 'Synthetic renamed zone',
        description: 'Retry description',
        lat: mode === 'Location' ? null : 9,
        lng: mode === 'Location' ? null : 8,
      }),
    )
    expect(upsertTagZone).toHaveBeenCalledTimes(mode === 'Radius' ? 2 : 1)
    if (mode !== 'Radius') expect(deleteTagZone).toHaveBeenCalledWith(created.id)
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] })
  })

  it('retains the partial tag while removing a possibly persisted zone fails, then accepts missing on retry', async () => {
    const created = locatedTag()
    vi.mocked(fetchTags).mockResolvedValue([])
    vi.mocked(createTag).mockResolvedValue(created)
    vi.mocked(updateTag).mockResolvedValue(created)
    vi.mocked(upsertTagZone).mockRejectedValueOnce(new Error('Zone response lost'))
    vi.mocked(deleteTagZone)
      .mockRejectedValueOnce(new Error('Zone deletion unavailable'))
      .mockRejectedValueOnce(new ApiError(404, 'not found'))
    renderTagsPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Create tag' }))
    fireEvent.change(screen.getByPlaceholderText('Tag name'), { target: { value: 'Synthetic retry tag' } })
    fireEvent.click(screen.getByRole('button', { name: 'Location' }))
    fireEvent.click(screen.getByRole('button', { name: 'Radius' }))
    fireEvent.click(screen.getByRole('button', { name: 'Create' }))
    await screen.findByText('Error: Zone response lost')
    fireEvent.click(screen.getByRole('button', { name: 'Point' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Error: Zone deletion unavailable')).toBeInTheDocument()
    expect(screen.getByPlaceholderText('Tag name')).toHaveValue('Synthetic retry tag')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(screen.queryByPlaceholderText('Tag name')).toBeNull())
    expect(createTag).toHaveBeenCalledTimes(1)
    expect(updateTag).toHaveBeenCalledTimes(2)
    expect(deleteTagZone).toHaveBeenCalledTimes(2)
    expect(deleteTagZone).toHaveBeenLastCalledWith(created.id)
  })
})
