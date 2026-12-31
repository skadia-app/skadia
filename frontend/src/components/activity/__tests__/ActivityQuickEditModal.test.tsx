import { allCounted } from '@/test/activityCounting'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ActivityQuickEditModal from '../ActivityQuickEditModal'
import { fetchActivity, updateActivity } from '@/api/activities'
import { ApiError } from '@/api/client'
import { assignActivitiesToTag, fetchTags, unassignActivitiesFromTag, type Tag } from '@/api/tags'
import type { Activity } from '@/api/types'
import { i18n } from '@/i18n/i18n'

const userPrefs = vi.hoisted(() => ({ locale: 'de', units: 'metric' as 'metric' | 'imperial' }))

vi.mock('@/api/activities', () => ({
  fetchActivity: vi.fn(() => new Promise(() => {})),
  fetchActivityStreams: vi.fn(async () => []),
  updateActivity: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => userPrefs,
}))

vi.mock('@/api/tags', () => ({
  fetchTags: vi.fn(async () => []),
  createTag: vi.fn(),
  assignActivitiesToTag: vi.fn(),
  unassignActivitiesFromTag: vi.fn(),
}))

vi.mock('../ActivityQuickEditMiniMap', () => ({
  default: () => <div data-testid="quick-edit-minimap" />,
  trackCoordsFromStreams: () => [],
}))

vi.mock('../SportTuplePicker', () => ({
  default: () => <button type="button">Sport Picker</button>,
}))

function activity(overrides: Partial<Activity> = {}): Activity {
  return {
    id: 'act-1',
    user_id: 'user-1',
    title: 'Partial row',
    description: null,
    sport_type: 'running',
    sub_type: null,
    is_electric: false,
    is_virtual: false,
    is_commute: false,
    counting: allCounted,
    started_at: '2026-05-01T10:00:00Z',
    elapsed_time_s: 3600,
    distance_m: 10000,
    elevation_gain_m: 100,
    elevation_loss_m: 100,
    is_indoor: false,
    tags: [],
    visibility: 'private',
    enrichment_status: 'complete',
    needs_classification: false,
    has_gps: true,
    created_at: '2026-05-01T10:00:00Z',
    updated_at: '2026-05-01T10:00:00Z',
    ...overrides,
  }
}

function renderModal(
  activityValue: Activity,
  client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } }),
  onSaved = vi.fn(),
) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ActivityQuickEditModal activity={activityValue} open onClose={vi.fn()} onSaved={onSaved} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

function tag(overrides: Partial<Tag> = {}): Tag {
  return {
    id: 'tag-1',
    name: 'Custom',
    color: '#F97316',
    text_color: '#ffffff',
    category: 'user',
    description: '',
    is_system: false,
    is_auto: false,
    conditions: null,
    conditions_logic: 'and',
    activity_count: 1,
    created_at: '2026-05-01T10:00:00Z',
    ...overrides,
  }
}

describe('ActivityQuickEditModal', () => {
  beforeEach(async () => {
    userPrefs.locale = 'de'
    userPrefs.units = 'metric'
    await i18n.changeLanguage('de')
    vi.mocked(fetchActivity).mockImplementation(() => new Promise(() => {}))
    vi.mocked(updateActivity).mockReset()
    vi.mocked(fetchTags).mockResolvedValue([])
    vi.mocked(assignActivitiesToTag).mockReset()
    vi.mocked(unassignActivitiesFromTag).mockReset()
  })

  it('does not render editable fields until the full activity is loaded', () => {
    renderModal(activity())

    expect(screen.getByText('Aktivität wird geladen...')).toBeInTheDocument()
    expect(screen.queryByText('Titel')).not.toBeInTheDocument()
    expect(screen.queryByText('Tags')).not.toBeInTheDocument()
  })

  it('localizes visible form labels and actions in English', async () => {
    await i18n.changeLanguage('en')
    userPrefs.locale = 'en'
    const user = userEvent.setup()
    const initial = activity({
      title: 'English row',
      tags: [],
      recording_device_name: 'Garmin Edge',
      recording_device_id: 'device-1',
    } as Partial<Activity>)
    vi.mocked(fetchActivity).mockResolvedValue(initial)

    renderModal(initial)

    expect(await screen.findByRole('heading', { name: 'Edit activity' })).toBeInTheDocument()
    expect(screen.getByText('Changes are applied when you save.')).toBeInTheDocument()
    expect(screen.getByText('Recording device')).toBeInTheDocument()
    expect(screen.getByLabelText('Title')).toHaveValue('English row')
    expect(screen.getByText('Sport type')).toBeInTheDocument()
    expect(screen.getByText('Privacy')).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'Private' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Details' }))
    expect(screen.getByLabelText('Hide map')).toBeInTheDocument()
    expect(screen.getByText('No tags')).toBeInTheDocument()
    expect(screen.getByPlaceholderText('Search or create tag...')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'More editing' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Save' })).toBeInTheDocument()
    expect(screen.queryByText('Aktivität bearbeiten')).not.toBeInTheDocument()
  })

  it('formats quick stats with user unit preferences', async () => {
    await i18n.changeLanguage('en')
    userPrefs.locale = 'en'
    userPrefs.units = 'imperial'
    const initial = activity({
      title: 'Imperial row',
      distance_m: 1609.344,
      elevation_gain_m: 100,
      elevation_loss_m: 50,
    })
    vi.mocked(fetchActivity).mockResolvedValue(initial)

    renderModal(initial)

    expect(await screen.findByRole('heading', { name: 'Edit activity' })).toBeInTheDocument()
    expect(screen.getByText('1.0 mi')).toBeInTheDocument()
    expect(screen.getByText('+328 ft / −164 ft')).toBeInTheDocument()
  })

  it('uses catalog keys without hardcoded quick-edit visibility or feel fallbacks', () => {
    const source = readFileSync(resolve(process.cwd(), 'src/components/activity/ActivityQuickEditModal.tsx'), 'utf8')

    expect(source).not.toMatch(/label:\s*['"](?:Private|Known people|Instance|Federation|Public)['"]/)
    expect(source).not.toMatch(/defaultValue:\s*VISIBILITY_OPTIONS/)
    expect(source).not.toMatch(/defaultValue:\s*fallback/)
  })

  it('preserves a typed title and applies independent tag changes on a real detail refresh', async () => {
    const user = userEvent.setup()
    const initial = activity({ tags: ['Custom', 'Old'] })
    const refreshed = activity({ title: 'Updated', tags: ['Custom', 'New'] })
    vi.mocked(fetchActivity).mockResolvedValueOnce(initial).mockResolvedValue(refreshed)
    vi.mocked(fetchTags).mockResolvedValue([tag(), tag({ id: 'old', name: 'Old' }), tag({ id: 'new', name: 'New' })])
    vi.mocked(updateActivity).mockResolvedValue({ ...refreshed, tags: ['New'] })
    const client = new QueryClient()
    renderModal(initial, client)
    const title = await screen.findByLabelText('Titel')
    await user.clear(title)
    await user.type(title, 'User typed')
    await user.click(screen.getByRole('button', { name: 'Custom entfernen' }))

    await act(async () => {
      await client.invalidateQueries({ queryKey: ['activity', initial.id] })
    })

    expect(await screen.findByRole('button', { name: 'New entfernen' })).toBeInTheDocument()
    expect(title).toHaveValue('User typed')
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(assignActivitiesToTag).not.toHaveBeenCalled()
    expect(unassignActivitiesFromTag).toHaveBeenCalledExactlyOnceWith('tag-1', [initial.id], {
      deferActivityFileRefresh: true,
    })
    expect(updateActivity).toHaveBeenLastCalledWith(initial.id, { title: 'User typed' })
  })

  it('keeps only the gear edit when a rule changes the detail and locks heatmap and load', async () => {
    const user = userEvent.setup()
    const initial = activity({ tags: ['Old'], visibility: 'public' })
    const refreshed = activity({
      title: 'Updated',
      tags: ['New'],
      is_virtual: true,
      counting: { ...allCounted, heatmap: false },
      counting_inherited: { load: ['primary'] },
    })
    vi.mocked(fetchActivity).mockResolvedValueOnce(initial).mockResolvedValue(refreshed)
    vi.mocked(fetchTags).mockResolvedValue([tag({ id: 'old', name: 'Old' }), tag({ id: 'new', name: 'New' })])
    vi.mocked(updateActivity).mockResolvedValue(refreshed)
    const client = new QueryClient()
    renderModal(initial, client)
    await user.click(await screen.findByRole('switch', { name: i18n.t('counting.areas.gear.label') }))
    await user.click(screen.getByRole('switch', { name: i18n.t('counting.areas.load.label') }))

    await act(async () => {
      await client.invalidateQueries({ queryKey: ['activity', initial.id] })
    })

    expect(await screen.findByDisplayValue('Updated')).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: i18n.t('counting.areas.load.label') })).toBeDisabled()
    expect(screen.getByRole('switch', { name: i18n.t('counting.areas.heatmap.label') })).toBeDisabled()
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(updateActivity).toHaveBeenCalledExactlyOnceWith(initial.id, { counting: { gear: false } })
    expect(assignActivitiesToTag).not.toHaveBeenCalled()
    expect(unassignActivitiesFromTag).not.toHaveBeenCalled()
  })

  it('reads back a counting update after a file refresh error and can undo the saved choice', async () => {
    const user = userEvent.setup()
    const initial = activity({ group_tags: [] })
    const saved = activity({ group_tags: [], counting: { ...allCounted, gear: false } })
    vi.mocked(fetchActivity).mockResolvedValueOnce(initial).mockResolvedValue(saved)
    const failure = new ApiError(500, 'File refresh failed')
    vi.mocked(updateActivity).mockRejectedValueOnce(failure).mockResolvedValue(initial)
    const client = new QueryClient()
    client.setQueryData(['lifetime-stats'], {})
    const onSaved = vi.fn()
    renderModal(initial, client, onSaved)
    const gear = await screen.findByRole('switch', { name: i18n.t('counting.areas.gear.label') })
    await user.click(gear)
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(await screen.findByText(i18n.t('activityQuickEdit.errors.partialSave'))).toBeInTheDocument()
    expect(screen.getByText(failure.message)).toBeInTheDocument()
    expect(client.getQueryData(['activity', initial.id])).toEqual(saved)
    expect(client.getQueryState(['lifetime-stats'])?.isInvalidated).toBe(true)
    expect(onSaved).not.toHaveBeenCalled()
    expect(gear).not.toBeChecked()
    await user.click(gear)
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(updateActivity).toHaveBeenNthCalledWith(2, initial.id, { counting: { gear: true } })
    expect(onSaved).toHaveBeenCalledTimes(1)
  })

  it('refreshes leaderboards when the saved activity has another subtype', async () => {
    const user = userEvent.setup()
    const initial = activity({ sport_type: 'cycling', sub_type: 'mountain' })
    vi.mocked(fetchActivity).mockResolvedValue(initial)
    vi.mocked(updateActivity).mockResolvedValue({ ...initial, title: 'Neu', sub_type: 'road' })
    const client = new QueryClient()
    client.setQueryData(['segment-leaderboard', 's'], [])
    client.setQueryData(['lifetime-stats'], {})
    renderModal(initial, client)
    await user.type(await screen.findByLabelText('Titel'), ' neu')
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(client.getQueryState(['segment-leaderboard', 's'])?.isInvalidated).toBe(true))
    expect(client.getQueryState(['lifetime-stats'])?.isInvalidated).toBe(false)
  })

  it('retries file synchronization after a committed edit even when no field changed again', async () => {
    const user = userEvent.setup()
    const initial = activity({ group_tags: [] })
    const saved = activity({ group_tags: [], counting: { ...allCounted, gear: false } })
    vi.mocked(fetchActivity).mockResolvedValueOnce(initial).mockResolvedValue(saved)
    const failure = new ApiError(500, 'File refresh failed')
    vi.mocked(updateActivity).mockRejectedValueOnce(failure).mockRejectedValueOnce(failure).mockResolvedValue(saved)
    const onSaved = vi.fn()
    renderModal(initial, new QueryClient(), onSaved)
    await user.click(await screen.findByRole('switch', { name: i18n.t('counting.areas.gear.label') }))
    const save = screen.getByRole('button', { name: 'Speichern' })
    for (const attempt of [1, 2]) {
      await user.click(save)
      expect(await screen.findByText(i18n.t('activityQuickEdit.errors.partialSave'))).toBeInTheDocument()
      expect(onSaved).not.toHaveBeenCalled()
      expect(updateActivity).toHaveBeenCalledTimes(attempt)
    }
    await user.click(save)
    expect(updateActivity).toHaveBeenNthCalledWith(2, initial.id, {})
    expect(updateActivity).toHaveBeenNthCalledWith(3, initial.id, {})
    expect(onSaved).toHaveBeenCalledWith(saved)
  })

  it('keeps the edit for retry without claiming partial success for an unrelated server change', async () => {
    const user = userEvent.setup()
    const initial = activity({ group_tags: [] })
    const refreshed = activity({ group_tags: [], counting: { ...allCounted, totals: false } })
    vi.mocked(fetchActivity).mockResolvedValueOnce(initial).mockResolvedValue(refreshed)
    vi.mocked(updateActivity).mockRejectedValueOnce(new Error('Save failed')).mockResolvedValue(refreshed)
    renderModal(initial)
    const gear = await screen.findByRole('switch', { name: i18n.t('counting.areas.gear.label') })
    await user.click(gear)
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(await screen.findByText('Save failed')).toBeInTheDocument()
    expect(screen.queryByText(i18n.t('activityQuickEdit.errors.partialSave'))).not.toBeInTheDocument()
    expect(screen.getByRole('switch', { name: i18n.t('counting.areas.totals.label') })).not.toBeChecked()
    expect(gear).not.toBeChecked()
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(updateActivity).toHaveBeenNthCalledWith(2, initial.id, { counting: { gear: false } })
  })

  it('requires a fresh detail on retry if the failed write could not be verified', async () => {
    const user = userEvent.setup()
    const initial = activity({ group_tags: [] })
    const saved = activity({ group_tags: [], counting: { ...allCounted, gear: false } })
    vi.mocked(fetchActivity).mockResolvedValueOnce(initial).mockRejectedValue(new Error('Offline'))
    vi.mocked(updateActivity).mockRejectedValueOnce(new Error('Write failed')).mockResolvedValue(initial)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(['lifetime-stats'], {})
    renderModal(initial, client)
    const gear = await screen.findByRole('switch', { name: i18n.t('counting.areas.gear.label') })
    await user.click(gear)
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(await screen.findByText('Write failed')).toBeInTheDocument()
    expect(screen.queryByText(i18n.t('activityQuickEdit.errors.partialSave'))).not.toBeInTheDocument()
    expect(client.getQueryState(['lifetime-stats'])?.isInvalidated).toBe(true)
    vi.mocked(fetchActivity).mockResolvedValue(saved)
    await user.click(gear)
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(updateActivity).toHaveBeenNthCalledWith(2, initial.id, { counting: { gear: true } })
  })

  it('resets the draft to the refreshed activity after a partial save error', async () => {
    const user = userEvent.setup()
    const initial = activity({ title: 'Initial', tags: ['Custom'] })
    const refreshed = activity({ title: 'Server after partial save', tags: [] })
    vi.mocked(fetchActivity).mockResolvedValueOnce(initial).mockResolvedValueOnce(refreshed)
    vi.mocked(fetchTags).mockResolvedValue([tag({ id: 'tag-1', name: 'Custom' })])
    vi.mocked(unassignActivitiesFromTag).mockResolvedValue(undefined)
    vi.mocked(updateActivity).mockRejectedValue(new Error('refresh failed'))

    renderModal(initial)

    const titleInput = await screen.findByLabelText('Titel')
    await user.clear(titleInput)
    await user.type(titleInput, 'Unsaved draft')
    await user.click(screen.getByRole('button', { name: 'Custom entfernen' }))
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(
      await screen.findByText(
        'Teilweise gespeichert. Bitte prüfe die Aktivität und speichere fehlende Änderungen erneut.',
      ),
    ).toBeInTheDocument()
    expect(screen.getByDisplayValue('Server after partial save')).toBeInTheDocument()
    expect(screen.queryByDisplayValue('Unsaved draft')).not.toBeInTheDocument()
  })

  it.each([true, false])('reads statistics again only after an exclusion was switched (%s)', async excluded => {
    const user = userEvent.setup()
    const loaded = activity()
    vi.mocked(fetchActivity).mockResolvedValue(loaded)
    vi.mocked(updateActivity).mockResolvedValue({ ...loaded, counting: { ...allCounted, totals: !excluded } })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    client.setQueryData(['activities', 'x'], {})
    client.setQueryData(['lifetime-stats', 'x'], {})

    renderModal(loaded, client)
    await user.type(await screen.findByLabelText('Titel'), ' 2')
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    await vi.waitFor(() => expect(client.getQueryState(['activities', 'x'])?.isInvalidated).toBe(true))
    expect(client.getQueryState(['lifetime-stats', 'x'])?.isInvalidated).toBe(excluded)
  })

  it('edits available areas only, keeping both sources of an inherited exclusion and the virtual lock', async () => {
    const user = userEvent.setup()
    const loaded = activity({
      parent_id: 'multisport',
      is_virtual: true,
      counting: { ...allCounted, records: false, heatmap: false, gear: false },
      counting_inherited: { load: ['multisport', 'primary'] },
    })
    vi.mocked(fetchActivity).mockResolvedValue(loaded)
    vi.mocked(updateActivity).mockResolvedValue(loaded)
    renderModal(loaded)
    const master = await screen.findByRole('switch', { name: i18n.t('counting.master') })
    expect(master).toHaveAccessibleDescription(expect.stringContaining(i18n.t('counting.partial')))
    const load = screen.getByRole('switch', { name: i18n.t('counting.areas.load.label') })
    expect(load).toBeDisabled()
    expect(load).not.toBeChecked()
    expect(screen.getByRole('link', { name: i18n.t('counting.parent') })).toHaveAttribute(
      'href',
      '/activities/multisport',
    )
    expect(screen.getByRole('link', { name: i18n.t('counting.primary') })).toHaveAttribute(
      'href',
      '/activities/primary',
    )
    expect(screen.getByRole('switch', { name: i18n.t('counting.areas.heatmap.label') })).toBeDisabled()
    await user.click(master)
    expect(master).toBeChecked()
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    await vi.waitFor(() =>
      expect(updateActivity).toHaveBeenCalledWith(loaded.id, { counting: { records: true, gear: true } }),
    )
  })

  it('leaves gear as chosen when switching off all other areas by keyboard', async () => {
    const user = userEvent.setup()
    const loaded = activity()
    vi.mocked(fetchActivity).mockResolvedValue(loaded)
    vi.mocked(updateActivity).mockResolvedValue(loaded)
    renderModal(loaded)
    const master = await screen.findByRole('switch', { name: i18n.t('counting.master') })
    master.focus()
    await user.keyboard(' ')
    expect(master).not.toBeChecked()
    expect(screen.getByRole('switch', { name: i18n.t('counting.areas.gear.label') })).toBeChecked()
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    await vi.waitFor(() =>
      expect(updateActivity).toHaveBeenCalledWith(loaded.id, {
        counting: { totals: false, load: false, records: false, segments: false, places: false, heatmap: false },
      }),
    )
  })

  it('defers tag endpoint path refresh and relies on one final activity refresh', async () => {
    const user = userEvent.setup()
    const initial = activity({ title: 'Initial', tags: ['Custom'] })
    vi.mocked(fetchActivity).mockResolvedValue(initial)
    vi.mocked(fetchTags).mockResolvedValue([tag({ id: 'tag-1', name: 'Custom' })])
    vi.mocked(unassignActivitiesFromTag).mockResolvedValue(undefined)
    vi.mocked(updateActivity).mockResolvedValue(activity({ title: 'Initial', tags: [] }))

    renderModal(initial)

    await screen.findByLabelText('Titel')
    await user.click(screen.getByRole('button', { name: 'Custom entfernen' }))
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(unassignActivitiesFromTag).toHaveBeenCalledWith('tag-1', ['act-1'], { deferActivityFileRefresh: true })
    expect(updateActivity).toHaveBeenCalledWith('act-1', {})
  })

  it.each([
    ['a tag change', true, undefined],
    ['a tag change that was saved in part', true, new Error('refresh failed')],
    ['another change', false, undefined],
  ])('refreshes the tag lists and the other details after %s', async (_, tagChange, failure) => {
    const user = userEvent.setup()
    const initial = activity({ tags: ['Custom'] })
    vi.mocked(fetchActivity).mockResolvedValue(initial)
    vi.mocked(fetchTags).mockResolvedValue([tag({ id: 'tag-1', name: 'Custom' })])
    vi.mocked(unassignActivitiesFromTag).mockResolvedValue(undefined)
    if (failure) vi.mocked(updateActivity).mockRejectedValue(failure)
    else vi.mocked(updateActivity).mockResolvedValue(initial)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    const others = [
      ['tag-activities', 'tag-1'],
      ['activity', 'second-device'],
    ]
    for (const key of [...others, ['activities', 'x']]) client.setQueryData(key, {})

    renderModal(initial, client)
    await user.type(await screen.findByLabelText('Titel'), ' 2')
    if (tagChange) await user.click(screen.getByRole('button', { name: 'Custom entfernen' }))
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    await vi.waitFor(() => expect(client.getQueryState(['activities', 'x'])?.isInvalidated).toBe(true))
    for (const key of others) expect(client.getQueryState(key)?.isInvalidated, key[0]).toBe(tagChange)
  })

  it('keeps detailed privacy controls collapsed until Details is opened and saves them through the modal', async () => {
    const user = userEvent.setup()
    const initial = activity({
      hide_map: false,
      data_visibility: {
        heart_rate: true,
        power: true,
      },
    })
    vi.mocked(fetchActivity).mockResolvedValue(initial)
    vi.mocked(updateActivity).mockResolvedValue({ ...initial, hide_map: true })

    renderModal(initial)

    expect(await screen.findByLabelText('Sichtbarkeit')).toBeInTheDocument()
    expect(screen.queryByLabelText('Karte ausblenden')).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /Details/ }))
    expect(screen.getByText('Andere sehen die Karte nicht. Du selbst siehst sie weiterhin.')).toBeInTheDocument()
    await user.click(screen.getByLabelText('Karte ausblenden'))
    expect(screen.queryByLabelText('Geschwindigkeit')).not.toBeInTheDocument()
    await user.click(screen.getByLabelText('Leistung ausblenden'))
    await user.click(screen.getByRole('button', { name: 'Speichern' }))

    expect(updateActivity).toHaveBeenCalledWith(
      'act-1',
      expect.objectContaining({
        hide_map: true,
        data_visibility: expect.objectContaining({ power: false }),
      }),
    )
  })

  it('targets the exact tag UUID across case variants and keeps custom indoor separate from the modifier', async () => {
    await i18n.changeLanguage('en')
    userPrefs.locale = 'en'
    const user = userEvent.setup()
    const initial = activity({
      title: 'Case variant test',
      is_indoor: true,
      tags: ['Frost', 'Indoor'],
    })
    vi.mocked(fetchActivity).mockResolvedValue(initial)
    vi.mocked(fetchTags).mockResolvedValue([
      tag({ id: 'sys-frost', name: 'Frost', is_system: true, system_code: 'frost', activity_count: 10 }),
      tag({ id: 'cust-frost', name: 'frost', is_system: false, system_code: null, activity_count: 5 }),
      tag({ id: 'sys-indoor', name: 'Indoor', is_system: true, system_code: 'is_indoor', activity_count: 8 }),
      tag({ id: 'cust-indoor', name: 'indoor', is_system: false, system_code: null, activity_count: 4 }),
    ])
    vi.mocked(assignActivitiesToTag).mockResolvedValue(undefined)
    vi.mocked(updateActivity).mockResolvedValue({ ...initial, tags: ['Frost', 'Indoor', 'frost', 'indoor'] })

    renderModal(initial)

    await screen.findByLabelText('Title')
    await user.click(screen.getByRole('button', { name: 'frost' }))
    await user.click(screen.getByRole('button', { name: 'indoor' }))
    await user.click(screen.getByRole('button', { name: 'Save' }))

    expect(assignActivitiesToTag).toHaveBeenCalledWith('cust-frost', ['act-1'], { deferActivityFileRefresh: true })
    expect(assignActivitiesToTag).toHaveBeenCalledWith('cust-indoor', ['act-1'], { deferActivityFileRefresh: true })
    expect(assignActivitiesToTag).not.toHaveBeenCalledWith('sys-frost', expect.anything(), expect.anything())
    expect(assignActivitiesToTag).not.toHaveBeenCalledWith('sys-indoor', expect.anything(), expect.anything())
    expect(updateActivity).toHaveBeenCalledWith('act-1', {})
  })

  it('excludes empty-id orphan choices and preserves unresolved legacy tags unless explicitly removed', async () => {
    await i18n.changeLanguage('en')
    userPrefs.locale = 'en'
    const user = userEvent.setup()
    const initial = activity({
      title: 'Legacy orphan test',
      tags: ['AssignedTag', 'LegacyOrphan', 'KeepOrphan'],
    })
    vi.mocked(fetchActivity).mockResolvedValue(initial)
    vi.mocked(fetchTags).mockResolvedValue([
      tag({ id: 'real-id', name: 'AssignedTag' }),
      tag({ id: '', name: 'EmptyIdOrphan', category: 'orphan', activity_count: 20 }),
      tag({ id: 'tag-added', name: 'AddedTag', activity_count: 3 }),
    ])
    vi.mocked(assignActivitiesToTag).mockResolvedValue(undefined)
    vi.mocked(updateActivity).mockResolvedValue({ ...initial, tags: ['KeepOrphan', 'AddedTag'] })

    renderModal(initial)

    await screen.findByLabelText('Title')
    expect(screen.queryByRole('button', { name: 'EmptyIdOrphan' })).toBeNull()

    await user.click(screen.getByRole('button', { name: 'AddedTag' }))
    await user.click(screen.getByRole('button', { name: 'Remove AssignedTag' }))
    await user.click(screen.getByRole('button', { name: 'Remove LegacyOrphan' }))
    await user.click(screen.getByRole('button', { name: 'Save' }))

    expect(unassignActivitiesFromTag).toHaveBeenCalledWith('real-id', ['act-1'], { deferActivityFileRefresh: true })
    expect(updateActivity).toHaveBeenCalledWith('act-1', { tags: ['KeepOrphan'] })
    expect(assignActivitiesToTag).toHaveBeenCalledWith('tag-added', ['act-1'], { deferActivityFileRefresh: true })
    expect(updateActivity).toHaveBeenCalledWith('act-1', {})
  })

  it('finds system tags by localized display name in tag search without offering duplicate creation', async () => {
    await i18n.changeLanguage('en')
    userPrefs.locale = 'en'
    const user = userEvent.setup()
    const initial = activity({ title: 'Localized tag search', tags: [] })
    vi.mocked(fetchActivity).mockResolvedValue(initial)
    vi.mocked(fetchTags).mockResolvedValue([
      tag({ id: 'tag-manual', name: 'manuell', is_system: true, system_code: 'manual_entry', activity_count: 4 }),
      tag({ id: 'tag-race', name: 'Wettkampf', is_system: true, system_code: 'race', activity_count: 8 }),
    ])

    renderModal(initial)

    const searchInput = await screen.findByPlaceholderText('Search or create tag...')
    await user.type(searchInput, 'Manual')

    expect(screen.getByRole('button', { name: 'Manual' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Create' })).not.toBeInTheDocument()

    await user.clear(searchInput)
    await user.type(searchInput, 'Race')

    expect(screen.getByRole('button', { name: 'Race' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Create' })).not.toBeInTheDocument()
  })

  it('shows the tags of other recordings without a way to remove them and does not save them', async () => {
    const user = userEvent.setup()
    const initial = activity({
      tags: ['Custom'],
      group_tags: [{ tag_id: 'tag-second', name: 'Second', activity_id: 'second-device', source: 'recording' }],
    })
    vi.mocked(fetchActivity).mockResolvedValue(initial)
    vi.mocked(fetchTags).mockResolvedValue([tag(), tag({ id: 'tag-second', name: 'Second' })])
    vi.mocked(updateActivity).mockResolvedValue(initial)

    renderModal(initial)

    const origin = 'Second: aus einer anderen Aufzeichnung'
    expect(await screen.findByText(origin)).toBeInTheDocument()
    expect(screen.getByText(/^Gestrichelte Tags/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Second entfernen' })).not.toBeInTheDocument()

    // Added here it is one of its own, until it is removed again.
    await user.click(await screen.findByRole('button', { name: 'Second' }))
    expect(screen.queryByText(origin)).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Second entfernen' }))
    expect(screen.getByText(origin)).toBeInTheDocument()

    await user.type(screen.getByLabelText('Titel'), ' 2')
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(updateActivity).toHaveBeenCalledExactlyOnceWith('act-1', { title: 'Partial row 2' })
    expect(assignActivitiesToTag).not.toHaveBeenCalled()
  })
})
