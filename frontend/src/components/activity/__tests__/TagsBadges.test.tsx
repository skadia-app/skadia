import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import TagsBadges from '../TagsBadges'
import { assignActivitiesToTag, createTag, fetchTags, unassignActivitiesFromTag, type Tag } from '@/api/tags'
import { updateActivity } from '@/api/activities'
import { i18n } from '@/i18n/i18n'

vi.mock('@/api/tags', () => ({
  fetchTags: vi.fn(async () => []),
  createTag: vi.fn(async () => ({ id: 'tag-new', name: 'Neu', activity_count: 0 })),
  assignActivitiesToTag: vi.fn(async () => undefined),
  unassignActivitiesFromTag: vi.fn(),
}))

vi.mock('@/api/activities', () => ({
  updateActivity: vi.fn(async () => ({ id: 'act-1', tags: ['Neu'], group_tags: [] })),
}))

vi.mock('../CommuteModal', () => ({
  default: () => <div data-testid="commute-modal" />,
}))

function newClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
}

function renderTags(
  tags: string[] = [],
  extraProps: Partial<React.ComponentProps<typeof TagsBadges>> = {},
  client = newClient(),
) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <TagsBadges tags={tags} activityId="act-1" {...extraProps} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('TagsBadges', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
    vi.mocked(fetchTags).mockReset().mockResolvedValue([])
    vi.mocked(assignActivitiesToTag).mockClear()
    vi.mocked(unassignActivitiesFromTag).mockClear()
    vi.mocked(updateActivity).mockClear()
  })

  it('assigns newly created tags through the tag junction endpoint', async () => {
    renderTags()

    fireEvent.click(screen.getByTitle('Tag hinzufügen'))
    fireEvent.change(screen.getByPlaceholderText('Tag suchen oder erstellen...'), { target: { value: 'Neu' } })
    fireEvent.click(screen.getByText('„Neu“ erstellen'))

    await waitFor(() => {
      expect(createTag).toHaveBeenCalledWith({ name: 'Neu' })
      expect(assignActivitiesToTag).toHaveBeenCalledWith('tag-new', ['act-1'])
      expect(updateActivity).toHaveBeenCalledWith('act-1', {})
    })
  })

  it.each(['add', 'remove'])(
    'refreshes the counts and the other details after %s, not the written detail',
    async change => {
      vi.mocked(fetchTags).mockResolvedValue([
        { id: 't-1', name: 'Tour', color: '#10b981', activity_count: 1 },
      ] as Tag[])
      const client = newClient()
      for (const key of [
        ['tag-activities', 't-1'],
        ['activity', 'act-1'],
        ['activity', 'second-device'],
      ]) {
        client.setQueryData(key, {})
      }
      renderTags(change === 'add' ? [] : ['Tour'], {}, client)
      if (change === 'add') {
        fireEvent.click(screen.getByTitle('Tag hinzufügen'))
        fireEvent.click(await screen.findByRole('button', { name: /Tour/ }))
      } else {
        await waitFor(() => expect(client.getQueryData(['tags'])).toHaveLength(1))
        fireEvent.click(screen.getByRole('button', { name: /Tour/ }))
      }

      await waitFor(() => expect(client.getQueryState(['tag-activities', 't-1'])?.isInvalidated).toBe(true))
      expect(fetchTags).toHaveBeenCalledTimes(2)
      expect(client.getQueryState(['activity', 'second-device'])?.isInvalidated).toBe(true)
      expect(client.getQueryState(['activity', 'act-1'])?.isInvalidated).toBe(false)
    },
  )

  it('refreshes the counts if the server answers with an error, as the change may be saved', async () => {
    vi.mocked(fetchTags).mockResolvedValue([{ id: 't-1', name: 'Tour', color: '#10b981', activity_count: 1 }] as Tag[])
    vi.mocked(unassignActivitiesFromTag).mockRejectedValueOnce(new Error('activities unassigned, but an update failed'))
    const client = newClient()
    client.setQueryData(['activity', 'act-1'], {})
    renderTags(['Tour'], {}, client)
    await waitFor(() => expect(client.getQueryData(['tags'])).toHaveLength(1))
    fireEvent.click(screen.getByRole('button', { name: /Tour/ }))

    await waitFor(() => expect(client.getQueryState(['activity', 'act-1'])?.isInvalidated).toBe(true))
    expect(fetchTags).toHaveBeenCalledTimes(2)
  })

  it('uses system_code for virtual lock, commute modal trigger, and localized display labels without hijacking custom tags', async () => {
    await i18n.changeLanguage('en')
    vi.mocked(fetchTags).mockResolvedValue([
      {
        id: 't-virt',
        name: 'VirtAlias',
        color: '#8b5cf6',
        is_system: true,
        system_code: 'is_virtual',
        activity_count: 1,
      },
      {
        id: 't-comm',
        name: 'CommuteAlias',
        color: '#6b7280',
        is_system: true,
        system_code: 'is_commute',
        activity_count: 2,
      },
      { id: 't-race', name: 'Wettkampf', color: '#dc2626', is_system: true, system_code: 'race', activity_count: 3 },
      { id: 't-custom-lift', name: 'Lift', color: '#10b981', is_system: false, system_code: null, activity_count: 4 },
    ] as Tag[])

    renderTags(['VirtAlias', 'Wettkampf', 'Lift'], {
      isVirtual: true,
      commuteContext: { hasGps: true, distanceM: 5000, startLat: 48.1, startLon: 11.5, endLat: 48.2, endLon: 11.6 },
    })

    expect(await screen.findByText('Virtual')).toBeInTheDocument()
    expect(screen.getByText('Race')).toBeInTheDocument()
    expect(screen.getByText('Lift')).toBeInTheDocument()
    expect(screen.queryByTitle('Remove Virtual')).toBeNull()
    expect(screen.getByRole('button', { name: 'Remove Race' })).toHaveClass(
      'focus-visible:opacity-100',
      'pointer-coarse:opacity-100',
    )

    fireEvent.click(screen.getByTitle('Add tag'))
    fireEvent.change(screen.getByPlaceholderText('Search or create tag...'), { target: { value: 'Commute' } })
    fireEvent.click(screen.getByRole('button', { name: /Commute/ }))
    expect(await screen.findByTestId('commute-modal')).toBeInTheDocument()
  })

  it('targets exact tag UUIDs across case variants and treats custom indoor/virtuell/pendeln strictly as custom tags', async () => {
    await i18n.changeLanguage('en')
    vi.mocked(fetchTags).mockResolvedValue([
      { id: 'sys-frost', name: 'Frost', color: '#38bdf8', is_system: true, system_code: 'frost', activity_count: 10 },
      {
        id: 'cust-frost',
        name: 'frost',
        color: '#fb923c',
        is_system: false,
        system_code: null,
        activity_count: 5,
      },
      {
        id: 'sys-indoor',
        name: 'Indoor',
        color: '#6366f1',
        is_system: true,
        system_code: 'is_indoor',
        activity_count: 8,
      },
      {
        id: 'cust-indoor',
        name: 'indoor',
        color: '#22c55e',
        is_system: false,
        system_code: null,
        activity_count: 3,
      },
      {
        id: 'cust-virt',
        name: 'virtuell',
        color: '#14b8a6',
        is_system: false,
        system_code: null,
        activity_count: 2,
      },
      {
        id: 'cust-commute',
        name: 'Pendeln',
        color: '#f59e0b',
        is_system: false,
        system_code: null,
        activity_count: 4,
      },
    ] as Tag[])

    renderTags(['Frost', 'indoor', 'virtuell'], {
      isVirtual: true,
      commuteContext: { hasGps: true, distanceM: 5000, startLat: 48.1, startLon: 11.5, endLat: 48.2, endLon: 11.6 },
    })

    // Assigned names render before the tag catalog can distinguish system and custom tags.
    fireEvent.click(screen.getByTitle('Add tag'))
    const customFrost = await screen.findByRole('button', { name: /frost/ })

    // Custom 'indoor' and custom 'virtuell' must stay removable (not hijacked as system modifiers).
    expect(screen.getByTitle('Remove indoor')).toBeInTheDocument()
    expect(screen.getByTitle('Remove virtuell')).toBeInTheDocument()
    expect(screen.getByTitle('Remove Frost')).toBeInTheDocument()

    // Adding custom 'frost' while system 'Frost' is assigned must mutate 'cust-frost', not 'sys-frost'.
    fireEvent.click(customFrost)
    await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull())
    expect(assignActivitiesToTag).toHaveBeenCalledWith('cust-frost', ['act-1'])

    // Adding custom 'Pendeln' without is_system/system_code must not open the commute modal.
    fireEvent.click(screen.getByTitle('Add tag'))
    fireEvent.click(await screen.findByRole('button', { name: /Pendeln/ }))
    await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull())
    expect(assignActivitiesToTag).toHaveBeenCalledWith('cust-commute', ['act-1'])
    expect(screen.queryByTestId('commute-modal')).toBeNull()

    // Removing custom 'indoor' must unassign 'cust-indoor', not 'sys-indoor'.
    fireEvent.click(screen.getByTitle('Remove indoor'))
    await waitFor(() => {
      expect(unassignActivitiesFromTag).toHaveBeenCalledWith('cust-indoor', ['act-1'])
    })
  })

  it('excludes empty-id orphan rows from the picker and preserves unresolved legacy tags on unrelated edits', async () => {
    await i18n.changeLanguage('en')
    vi.mocked(fetchTags).mockResolvedValue([
      { id: '', name: 'OrphanChoice', color: '#999999', category: 'orphan', is_system: false, activity_count: 12 },
      { id: 'real-1', name: 'RealTag', color: '#10b981', is_system: false, system_code: null, activity_count: 3 },
    ] as Tag[])

    renderTags(['LegacyOrphan', 'SecondOrphan'])

    fireEvent.click(screen.getByTitle('Add tag'))
    expect(await screen.findByRole('button', { name: /RealTag/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /OrphanChoice/ })).toBeNull()

    // Adding a real tag preserves unresolved legacy strings via junction + empty activity patch.
    fireEvent.click(screen.getByRole('button', { name: /RealTag/ }))
    await waitFor(() => {
      expect(assignActivitiesToTag).toHaveBeenCalledWith('real-1', ['act-1'])
      expect(updateActivity).toHaveBeenCalledWith('act-1', {})
    })

    // Explicitly removing one unresolved legacy string preserves the remaining unresolved entry.
    fireEvent.click(screen.getByTitle('Remove LegacyOrphan'))
    await waitFor(() => {
      expect(updateActivity).toHaveBeenCalledWith('act-1', { tags: ['SecondOrphan'] })
    })
  })

  it('leads from the tags of other recordings to them and offers no removal, but can add them', async () => {
    vi.mocked(fetchTags).mockResolvedValue([
      { id: 't-own', name: 'Tour', color: '#10b981', activity_count: 2 },
      { id: 't-race', name: 'Rennen', color: '#dc2626', is_system: true, system_code: 'race', activity_count: 1 },
    ] as Tag[])
    renderTags(['Tour'], {
      groupTags: [
        { tag_id: 't-race', name: 'Rennen', activity_id: 'second-device', source: 'recording' },
        { tag_id: 't-gone', name: 'Koppeltraining', activity_id: 'run-leg', source: 'part' },
      ],
    })

    const race = await screen.findByRole('link', { name: 'Wettkampf: aus einer anderen Aufzeichnung' })
    expect(race).toHaveAttribute('href', '/activities/second-device')
    expect(screen.getByRole('link', { name: 'Koppeltraining: aus einem Teil dieser Aktivität' })).toHaveAttribute(
      'href',
      '/activities/run-leg',
    )
    expect(screen.getAllByRole('button', { name: /entfernen/ })).toHaveLength(1)

    fireEvent.click(screen.getByTitle('Tag hinzufügen'))
    fireEvent.click(screen.getByRole('button', { name: /Wettkampf/ }))
    await waitFor(() => expect(assignActivitiesToTag).toHaveBeenCalledWith('t-race', ['act-1']))
  })
})
