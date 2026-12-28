import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import {
  deleteTag,
  deleteOrphanTag,
  deleteTagZone,
  fetchTags,
  fetchTagActivities,
  seedDefaultTags,
  unassignActivitiesFromTag,
  getTagDeleteImpact,
  getTagMergePreview,
  mergeTags,
  updateTag,
  upsertTagZone,
  type Tag,
} from '@/api/tags'
import { refreshTagList } from '@/hooks/useTagList'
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
  seedDefaultTags: vi.fn(async () => []),
}))

vi.mock('maplibre-gl', () => {
  const api = { Map: vi.fn(), Marker: vi.fn() }
  return { ...api, default: api }
})

vi.mock('@/components/ZoneEditor', () => ({ default: () => null }))

const { openModal } = vi.hoisted(() => ({ openModal: vi.fn() }))
vi.mock('@/lib/modal', () => ({ useModal: () => ({ openModal }) }))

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

function renderTagsPage(initialEntry = '/workshop/tags', confirmed?: Tag) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60_000 }, mutations: { retry: false } },
  })
  if (confirmed) refreshTagList(queryClient, confirmed)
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

  it.each([
    ['nothing', [], 1],
    ['a tag', [{ id: 'seeded', name: 'Seeded' }], 2],
  ])('loads the list again only if seeding created something (%s)', async (_, created, loads) => {
    const tag = makeTag({ id: 'known', name: 'Known tag' })
    // The first load ends after the seeding, so the order of the two answers does not matter.
    let finishLoad!: (tags: Tag[]) => void
    vi.mocked(fetchTags).mockReturnValueOnce(new Promise(resolve => (finishLoad = resolve)))
    const after = [tag, ...created.map(makeTag)]
    vi.mocked(fetchTags).mockResolvedValue(after)
    vi.mocked(seedDefaultTags).mockResolvedValueOnce(after.map(item => ({ ...item })))
    renderTagsPage()
    await waitFor(() => expect(seedDefaultTags).toHaveBeenCalledTimes(1))
    await act(async () => finishLoad([tag]))
    expect(await screen.findAllByText(after.at(-1)!.name)).not.toHaveLength(0)
    expect(fetchTags).toHaveBeenCalledTimes(loads)
  })

  it('keeps a confirmed map tag visible until a complete list can be loaded', async () => {
    const tag = makeTag({ id: 'pin', name: 'Crossing', lat: 0, lng: 0 })
    const list = [tag, makeTag({ name: 'Other' })]
    vi.mocked(seedDefaultTags).mockResolvedValueOnce(list)
    vi.mocked(fetchTags).mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce(list)
    const { queryClient } = renderTagsPage('/workshop/tags', tag)
    expect(await screen.findByText(i18n.t('map.locationMenu.tagsLoadError'))).toBeInTheDocument()
    expect(within(screen.getByRole('table')).getByText(tag.name)).toBeInTheDocument()
    expect(queryClient.getQueryData(['tags'])).toBeUndefined()
    fireEvent.click(screen.getByText(i18n.t('common.retry')))
    await waitFor(() => expect(within(screen.getByRole('table')).getByText('Other')).toBeInTheDocument())
    expect(within(screen.getByRole('table')).getAllByText(tag.name)).toHaveLength(1)
    expect(queryClient.getQueryData(['tags'])).toEqual(list)
    expect(fetchTags).toHaveBeenCalledTimes(2)
  })

  it('links a tag without counted activities to the activity list', async () => {
    vi.mocked(fetchTags).mockResolvedValue([
      makeTag({ id: 'unused', name: 'Unused' }),
      makeTag({ id: 'used', name: 'Used', activity_count: 2 }),
    ])
    renderTagsPage()
    expect(await screen.findByRole('link', { name: '0' })).toHaveAttribute('href', '/activities?include_tags=unused')
    expect(screen.getByRole('button', { name: '2' })).toBeInTheDocument()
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

  it('blocks delete confirmation when impact fails, allows retry, and invalidates affected queries on delete', async () => {
    const customTag = makeTag({ id: 'custom-1', name: 'Gravel', activity_count: 3 })
    vi.mocked(fetchTags).mockResolvedValue([customTag])
    vi.mocked(getTagDeleteImpact).mockRejectedValueOnce(new Error('network error')).mockResolvedValueOnce({
      activity_assignments: 3,
      has_zone: true,
      route_links: 2,
      removal_history: 4,
      automation_rule_refs: 2,
    })
    vi.mocked(deleteTag).mockResolvedValue(undefined)

    const { invalidateSpy } = renderTagsPage()

    expect(await screen.findByText('Gravel')).toBeInTheDocument()
    fireEvent.click(screen.getByTitle('Delete'))

    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('Could not load deletion impact.')).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Delete' })).toBeDisabled()
    expect(deleteTag).not.toHaveBeenCalled()

    fireEvent.click(within(dialog).getByRole('button', { name: 'Try again' }))

    expect(await within(dialog).findByText('3 activity assignments will be removed.')).toBeInTheDocument()
    expect(within(dialog).getByText('The linked location zone will be deleted.')).toBeInTheDocument()
    expect(within(dialog).getByText('2 route links will be removed.')).toBeInTheDocument()
    expect(within(dialog).getByText('4 removal history entries will be deleted.')).toBeInTheDocument()
    expect(
      within(dialog).getByText(
        'Warning: 2 automation rules reference this tag and will be flagged with a warning after deletion.',
      ),
    ).toBeInTheDocument()

    const confirmDeleteBtn = within(dialog).getByRole('button', { name: 'Delete' })
    expect(confirmDeleteBtn).toBeEnabled()
    fireEvent.click(confirmDeleteBtn)

    await waitFor(() => expect(deleteTag).toHaveBeenCalledWith('custom-1', expect.anything()))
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

  it('displays surviving vs discarded assignment breakdown for modifier targets and keeps long rule lists scrollable', async () => {
    const srcTag = makeTag({ id: 'src-1', name: 'Old Tag' })
    const ebikeTag = makeTag({ id: 'tgt-ebike', name: 'E-Bike', is_system: true, system_code: 'is_electric' })
    vi.mocked(fetchTags).mockResolvedValue([srcTag, ebikeTag])
    vi.mocked(getTagMergePreview).mockResolvedValueOnce({
      activity_assignments: 5,
      transferable_assignments: 2,
      already_present_assignments: 1,
      discarded_assignments: 2,
      route_links: 2,
      source_has_zone: true,
      target_has_zone: true,
      affected_rules: Array.from({ length: 12 }, (_, idx) => ({ id: `r-${idx}`, name: `Affected Rule ${idx}` })),
      blocked_reason: 'rule_conflict',
      conflicting_rules: [{ id: 'r-conflict', name: 'Import Weather', reason: 'field_trigger' }],
    })

    renderTagsPage()

    fireEvent.change(await screen.findByLabelText('Source tag (will be deleted)'), { target: { value: 'src-1' } })
    fireEvent.change(screen.getByLabelText('Target tag (kept)'), { target: { value: 'tgt-ebike' } })
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }))

    const dialog = await screen.findByRole('dialog')
    expect(getTagMergePreview).toHaveBeenCalledWith('tgt-ebike', 'src-1')
    expect(await within(dialog).findByText('2 activity assignments will be transferred.')).toBeInTheDocument()
    expect(within(dialog).getByText('1 activity already has the target tag.')).toBeInTheDocument()
    expect(
      within(dialog).getByText(
        'Warning: 2 activity assignments are not eligible for the target tag (e.g. non-cycling activities for E-Bike) and will be discarded on merge.',
      ),
    ).toBeInTheDocument()
    expect(within(dialog).getByText('2 route links will be transferred.')).toBeInTheDocument()
    expect(within(dialog).getByText('Affected Rule 11')).toBeInTheDocument()
    expect(within(dialog).getByText('Import Weather')).toBeInTheDocument()
    expect(within(dialog).getByText(/Weather tags cannot be used in import rules/)).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Confirm merge' })).toBeDisabled()
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeInTheDocument()
    expect(dialog.querySelector('.overflow-y-auto')).not.toBeNull()
    expect(mergeTags).not.toHaveBeenCalled()
  })

  it('refetches merge preview on every open and after a merge conflict, and invalidates affected queries on merge', async () => {
    const srcTag = makeTag({ id: 'src-1', name: 'Old Tag' })
    const tgtTag = makeTag({ id: 'tgt-1', name: 'Target Tag' })
    vi.mocked(fetchTags).mockResolvedValue([srcTag, tgtTag])
    vi.mocked(getTagMergePreview)
      .mockResolvedValueOnce({
        activity_assignments: 2,
        transferable_assignments: 2,
        already_present_assignments: 0,
        discarded_assignments: 0,
        route_links: 0,
        source_has_zone: false,
        target_has_zone: false,
        affected_rules: [],
      })
      .mockResolvedValueOnce({
        activity_assignments: 3,
        transferable_assignments: 3,
        already_present_assignments: 0,
        discarded_assignments: 0,
        route_links: 0,
        source_has_zone: false,
        target_has_zone: false,
        affected_rules: [{ id: 'r-1', name: 'Rewritable Rule' }],
      })
      .mockResolvedValueOnce({
        activity_assignments: 3,
        transferable_assignments: 3,
        already_present_assignments: 0,
        discarded_assignments: 0,
        route_links: 0,
        source_has_zone: false,
        target_has_zone: false,
        affected_rules: [{ id: 'r-1', name: 'Rewritable Rule' }],
        blocked_reason: 'rule_conflict',
        conflicting_rules: [{ id: 'r-1', name: 'Rewritable Rule', reason: 'conflicting_tag_actions' }],
      })
      .mockResolvedValueOnce({
        activity_assignments: 3,
        transferable_assignments: 3,
        already_present_assignments: 0,
        discarded_assignments: 0,
        route_links: 0,
        source_has_zone: false,
        target_has_zone: false,
        affected_rules: [],
      })
    vi.mocked(mergeTags)
      .mockResolvedValueOnce({
        status: 'conflict',
        reason: 'rule_conflict',
        conflicting_rules: [{ id: 'r-1', name: 'Rewritable Rule', reason: 'conflicting_tag_actions' }],
      })
      .mockResolvedValueOnce(tgtTag)

    const { invalidateSpy } = renderTagsPage()

    fireEvent.change(await screen.findByLabelText('Source tag (will be deleted)'), { target: { value: 'src-1' } })
    fireEvent.change(screen.getByLabelText('Target tag (kept)'), { target: { value: 'tgt-1' } })

    // First open -> preview #1
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }))
    let dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('2 activity assignments will be transferred.')).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))

    // Reopen same pair -> must refetch preview #2 (not reuse stale cache)
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }))
    dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('3 activity assignments will be transferred.')).toBeInTheDocument()
    expect(getTagMergePreview).toHaveBeenCalledTimes(2)

    const confirmBtn = within(dialog).getByRole('button', { name: 'Confirm merge' })
    expect(confirmBtn).toBeEnabled()
    fireEvent.click(confirmBtn)

    await waitFor(() => expect(mergeTags).toHaveBeenCalledWith('tgt-1', 'src-1'))
    expect(await within(dialog).findByText(/Contradictory tag actions in the same rule/)).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Confirm merge' })).toBeDisabled()
    await waitFor(() => expect(getTagMergePreview).toHaveBeenCalledTimes(3))

    // Close and reopen -> preview #4 succeeds cleanly and merges
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }))
    dialog = await screen.findByRole('dialog')
    const confirmBtn2 = await within(dialog).findByRole('button', { name: 'Confirm merge' })
    await waitFor(() => expect(confirmBtn2).toBeEnabled())
    fireEvent.click(confirmBtn2)

    await waitFor(() => expect(mergeTags).toHaveBeenCalledTimes(2))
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

  it('keeps deletion confirmation open and disabled until the request finishes', async () => {
    const tag = makeTag({ id: 'pending-tag', name: 'Pending tag' })
    vi.mocked(fetchTags).mockResolvedValue([tag])
    vi.mocked(getTagDeleteImpact).mockResolvedValue({
      activity_assignments: 0,
      has_zone: false,
      route_links: 0,
      removal_history: 0,
      automation_rule_refs: 0,
    })
    let finishDelete!: () => void
    vi.mocked(deleteTag).mockReturnValueOnce(
      new Promise<void>(resolve => {
        finishDelete = resolve
      }),
    )
    renderTagsPage()
    fireEvent.click(await screen.findByTitle('Delete'))
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByRole('button', { name: 'Delete' })
    await waitFor(() => expect(confirm).toBeEnabled())
    fireEvent.click(confirm)
    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Deleting...' })).toBeDisabled())
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeDisabled()
    fireEvent.keyDown(dialog.querySelector('[tabindex]')!, { key: 'Escape' })
    expect(dialog).toBeInTheDocument()
    finishDelete()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('loads assignments on expansion and invalidates their views after unassigning', async () => {
    const tag = makeTag({ id: 'assigned-tag', name: 'Assigned tag', activity_count: 1 })
    vi.mocked(fetchTags).mockResolvedValue([tag])
    vi.mocked(fetchTagActivities).mockResolvedValue([
      {
        id: 'activity-alpha',
        title: 'Morning ride',
        sport_type: 'cycling',
        started_at: '',
        tagged_activity_ids: ['activity-alpha'],
      },
    ])
    vi.mocked(unassignActivitiesFromTag).mockResolvedValue(undefined)
    const { invalidateSpy } = renderTagsPage()
    fireEvent.click(await screen.findByTitle('Show / manage activities'))
    expect(await screen.findByRole('link', { name: 'Morning ride' })).toHaveAttribute(
      'href',
      '/activities/activity-alpha',
    )
    expect(fetchTagActivities).toHaveBeenCalledWith(tag.id)
    await waitFor(() => expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] }))
    invalidateSpy.mockClear()
    fireEvent.click(screen.getByTitle('Remove from tag'))
    await waitFor(() => expect(unassignActivitiesFromTag).toHaveBeenCalledWith(tag.id, ['activity-alpha']))
    await waitFor(() => {
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tag-activities'] })
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] })
      expect(invalidatedRoots(invalidateSpy)).toEqual(
        expect.arrayContaining(['activities', 'activities-infinite', 'activity']),
      )
    })
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('link', { name: 'Morning ride' })).toBeNull()
  })

  it.each([false, true])('closes and reopens assignments independently of an editor (URL: %s)', async viaURL => {
    const tag = makeTag({ id: 'synthetic-assigned', name: 'Synthetic assigned tag', activity_count: 1 })
    vi.mocked(fetchTags).mockResolvedValue([tag])
    vi.mocked(fetchTagActivities).mockResolvedValue([
      {
        id: 'synthetic-activity',
        title: 'Synthetic activity',
        sport_type: 'cycling',
        started_at: '',
        tagged_activity_ids: ['synthetic-activity'],
      },
    ])
    renderTagsPage(viaURL ? `/workshop/tags?edit=${tag.id}` : '/workshop/tags')
    if (!viaURL) fireEvent.click(await screen.findByTitle('Edit'))
    expect(await screen.findByRole('link', { name: 'Synthetic activity' })).toBeInTheDocument()
    fireEvent.change(screen.getByPlaceholderText('Tag name'), { target: { value: 'Synthetic unsaved draft' } })
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('link', { name: 'Synthetic activity' })).toBeNull()
    expect(screen.getByPlaceholderText('Tag name')).toHaveValue('Synthetic unsaved draft')
    expect(screen.getByRole('button', { name: 'Save' })).toBeInTheDocument()
    fireEvent.click(screen.getByTitle('Show / manage activities'))
    expect(await screen.findByRole('link', { name: 'Synthetic activity' })).toBeInTheDocument()
    fireEvent.click(screen.getByTitle('Show / manage activities'))
    expect(screen.queryByRole('link', { name: 'Synthetic activity' })).toBeNull()
    fireEvent.click(screen.getByTitle('Edit'))
    expect(await screen.findByRole('link', { name: 'Synthetic activity' })).toBeInTheDocument()
    expect(screen.getByPlaceholderText('Tag name')).toHaveValue('Synthetic unsaved draft')
  })

  it('keeps orphan removal separate from editable tags and blocks duplicate removals while pending', async () => {
    const normal = makeTag({ id: 'custom-normal', name: 'Editable tag' })
    const orphan = makeTag({ id: '', name: 'Orphan label', category: 'orphan', activity_count: 2 })
    vi.mocked(fetchTags).mockResolvedValue([normal, orphan])
    let finishRemoval!: (result: { affected: number }) => void
    vi.mocked(deleteOrphanTag).mockReturnValueOnce(
      new Promise<{ affected: number }>(resolve => {
        finishRemoval = resolve
      }),
    )
    const { invalidateSpy } = renderTagsPage()
    await screen.findByText('Orphan label')
    const [regularTable, orphanTable] = screen.getAllByRole('table')
    expect(within(regularTable).getByText('Editable tag')).toBeInTheDocument()
    expect(within(regularTable).queryByText('Orphan label')).toBeNull()
    expect(within(orphanTable).queryByTitle('Edit')).toBeNull()
    expect(within(orphanTable).queryByTitle('Delete')).toBeNull()
    const remove = within(orphanTable).getByRole('button', { name: 'Remove Orphan label' })
    await waitFor(() => expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] }))
    invalidateSpy.mockClear()
    fireEvent.click(remove)
    await waitFor(() => expect(remove).toBeDisabled())
    expect(deleteOrphanTag).toHaveBeenCalledWith('Orphan label')
    finishRemoval({ affected: 2 })
    await waitFor(() => expect(remove).toBeEnabled())
    await waitFor(() => {
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] })
      expect(invalidatedRoots(invalidateSpy)).toEqual(
        expect.arrayContaining(['activities', 'activities-infinite', 'activity']),
      )
    })
  })

  it('excludes orphan and system tags from merge sources while allowing system targets', async () => {
    const custom = makeTag({ id: 'custom-source', name: 'Custom source' })
    const system = makeTag({ id: 'system-target', name: 'System target', is_system: true })
    const orphan = makeTag({ id: '', name: 'Orphan label', category: 'orphan' })
    vi.mocked(fetchTags).mockResolvedValue([custom, system, orphan])
    renderTagsPage()
    const source = await screen.findByLabelText('Source tag (will be deleted)')
    const target = screen.getByLabelText('Target tag (kept)')
    expect(within(source).getByRole('option', { name: 'Custom source' })).toBeInTheDocument()
    expect(within(source).queryByRole('option', { name: 'System target' })).toBeNull()
    expect(within(source).queryByRole('option', { name: 'Orphan label' })).toBeNull()
    expect(within(target).getByRole('option', { name: 'System target' })).toBeInTheDocument()
    expect(within(target).queryByRole('option', { name: 'Orphan label' })).toBeNull()
    fireEvent.change(source, { target: { value: custom.id } })
    expect(within(target).queryByRole('option', { name: 'Custom source' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Merge' })).toBeDisabled()
    fireEvent.change(target, { target: { value: system.id } })
    expect(screen.getByRole('button', { name: 'Merge' })).toBeEnabled()
  })

  it('opens a URL-selected editor after loading and scrolls only once', async () => {
    const tag = makeTag({ id: 'url-tag', name: 'URL tag' })
    let loadTags!: (tags: Tag[]) => void
    vi.mocked(fetchTags).mockReturnValue(
      new Promise<Tag[]>(resolve => {
        loadTags = resolve
      }),
    )
    renderTagsPage('/workshop/tags?edit=url-tag')
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    loadTags([tag])
    expect(await screen.findByDisplayValue('URL tag')).toBeInTheDocument()
    await waitFor(() => expect(Element.prototype.scrollIntoView).toHaveBeenCalledTimes(1))
    fireEvent.change(screen.getByPlaceholderText('Optional description'), { target: { value: 'Unsaved description' } })
    expect(Element.prototype.scrollIntoView).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Create tag' }))
    expect(screen.queryByDisplayValue('URL tag')).toBeNull()
    expect(screen.getByPlaceholderText('Tag name')).toHaveValue('')
    expect(screen.getByPlaceholderText('Optional description')).toHaveValue('')
  })

  it('keeps merge pending until completion and clears both selectors on success', async () => {
    const source = makeTag({ id: 'pending-source', name: 'Pending source' })
    const target = makeTag({ id: 'pending-target', name: 'Pending target' })
    vi.mocked(fetchTags).mockResolvedValue([source, target])
    vi.mocked(getTagMergePreview).mockResolvedValue({
      activity_assignments: 0,
      transferable_assignments: 0,
      already_present_assignments: 0,
      discarded_assignments: 0,
      route_links: 0,
      source_has_zone: false,
      target_has_zone: false,
      affected_rules: [],
    })
    let finishMerge!: (tag: Tag) => void
    vi.mocked(mergeTags).mockReturnValueOnce(
      new Promise<Tag>(resolve => {
        finishMerge = resolve
      }),
    )
    renderTagsPage()
    fireEvent.change(await screen.findByLabelText('Source tag (will be deleted)'), { target: { value: source.id } })
    fireEvent.change(screen.getByLabelText('Target tag (kept)'), { target: { value: target.id } })
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }))
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByRole('button', { name: 'Confirm merge' })
    await waitFor(() => expect(confirm).toBeEnabled())
    fireEvent.click(confirm)
    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeDisabled())
    fireEvent.keyDown(dialog.querySelector('[tabindex]')!, { key: 'Escape' })
    expect(dialog).toBeInTheDocument()
    finishMerge(target)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getByLabelText('Source tag (will be deleted)')).toHaveValue('')
    expect(screen.getByLabelText('Target tag (kept)')).toHaveValue('')
    expect(screen.getByText(i18n.t('tagsPage.merge.success', { tag: target.name }))).toBeInTheDocument()
  })

  it('closes merge preview and reports an unexpected merge failure', async () => {
    const source = makeTag({ id: 'error-source', name: 'Error source' })
    const target = makeTag({ id: 'error-target', name: 'Error target' })
    vi.mocked(fetchTags).mockResolvedValue([source, target])
    vi.mocked(getTagMergePreview).mockResolvedValue({
      activity_assignments: 0,
      transferable_assignments: 0,
      already_present_assignments: 0,
      discarded_assignments: 0,
      route_links: 0,
      source_has_zone: false,
      target_has_zone: false,
      affected_rules: [],
    })
    vi.mocked(mergeTags).mockRejectedValueOnce(new Error('Merge unavailable'))
    const { invalidateSpy } = renderTagsPage()
    fireEvent.change(await screen.findByLabelText('Source tag (will be deleted)'), { target: { value: source.id } })
    fireEvent.change(screen.getByLabelText('Target tag (kept)'), { target: { value: target.id } })
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }))
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByRole('button', { name: 'Confirm merge' })
    await waitFor(() => expect(confirm).toBeEnabled())
    invalidateSpy.mockClear()
    fireEvent.click(confirm)
    await waitFor(() =>
      expect(openModal).toHaveBeenCalledWith(
        expect.objectContaining({
          title: i18n.t('tagsPage.merge.failedTitle'),
          message: 'Error: Merge unavailable',
        }),
      ),
    )
    // The server also reports what fails after the merge, so the source may be gone.
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['tags'] })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.getByLabelText('Source tag (will be deleted)')).toHaveValue(source.id)
    expect(screen.getByLabelText('Target tag (kept)')).toHaveValue(target.id)
  })

  it('offers no merge with a tag that is gone after a failed merge', async () => {
    const source = makeTag({ id: 'gone-source', name: 'Gone source' })
    const target = makeTag({ id: 'kept-target', name: 'Kept target' })
    const other = makeTag({ id: 'other-source', name: 'Other source' })
    vi.mocked(fetchTags).mockResolvedValue([source, target, other])
    vi.mocked(getTagMergePreview).mockResolvedValue({
      activity_assignments: 0,
      transferable_assignments: 0,
      already_present_assignments: 0,
      discarded_assignments: 0,
      route_links: 0,
      source_has_zone: false,
      target_has_zone: false,
      affected_rules: [],
    })
    vi.mocked(mergeTags).mockImplementationOnce(async () => {
      vi.mocked(fetchTags).mockResolvedValue([target, other])
      throw new Error('tags merged, but the updates after it failed')
    })
    renderTagsPage()
    const sourceField = await screen.findByLabelText('Source tag (will be deleted)')
    fireEvent.change(sourceField, { target: { value: source.id } })
    fireEvent.change(screen.getByLabelText('Target tag (kept)'), { target: { value: target.id } })
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }))
    const confirm = within(await screen.findByRole('dialog')).getByRole('button', { name: 'Confirm merge' })
    await waitFor(() => expect(confirm).toBeEnabled())
    fireEvent.click(confirm)

    await waitFor(() => expect(screen.getByRole('button', { name: 'Merge' })).toBeDisabled())
    expect(sourceField).toHaveValue('')
    fireEvent.change(sourceField, { target: { value: other.id } })
    expect(screen.getByRole('button', { name: 'Merge' })).toBeEnabled()
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})
