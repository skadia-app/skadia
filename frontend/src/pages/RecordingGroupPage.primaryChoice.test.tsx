import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { lazy, type ReactNode } from 'react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { revertFusion } from '@/api/fusion'
import { ApiError } from '@/api/client'
import {
  dissolveRecordingGroup,
  releaseRecordings,
  fetchRecordingGroup,
  keepGroupSports,
  type RecordingGroupDetail,
  setGroupPrimary,
  setGroupPrimaryAuto,
  setGroupSportType,
} from '@/api/recordingGroups'
import type { RecordingGroupMember, RecordingGroupPrimaryChoice } from '@/api/types'
import { modifierLabel } from '@/lib/sportModifiers'
import { i18n } from '@/i18n/i18n'
import RecordingGroupPage from './RecordingGroupPage'

const addToast = vi.fn()
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/components/comparison/MultiTrackMap', () => ({ default: () => null }))
vi.mock('@/components/comparison/StreamChartContainer', () => ({ default: () => null }))
vi.mock('@/components/comparison/ComparisonSummaryTable', () => ({ default: () => null }))
vi.mock('@/api/activities', () => ({
  fetchActivity: vi.fn(async (id: string) => ({ id })),
  fetchActivityStreams: vi.fn(async () => ({})),
}))
vi.mock('@/api/fusion', () => ({ revertFusion: vi.fn() }))
vi.mock('@/api/recordingGroups', () => ({
  releaseRecordings: vi.fn(),
  fetchRecordingGroup: vi.fn(),
  setGroupPrimary: vi.fn(async () => undefined),
  setGroupPrimaryAuto: vi.fn(async () => undefined),
  setGroupSportType: vi.fn(),
  keepGroupSports: vi.fn(),
  dissolveRecordingGroup: vi.fn(),
}))

function member(id: string, device: string): RecordingGroupMember {
  return {
    activity_id: id,
    is_fused: false,
    fusion_source_count: 0,
    is_primary: false,
    title: null,
    title_auto: null,
    started_at: '2026-05-31T08:00:00Z',
    sport_type: 'cycling',
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    distance_m: 1000,
    elapsed_time_s: 600,
    field_richness: 2,
    source_device: device,
    source: null,
    original_file_format: 'fit',
    has_gps: true,
    elevation_gain_m: null,
    elevation_loss_m: null,
  }
}

function group(primary: string, choice: RecordingGroupPrimaryChoice): RecordingGroupDetail {
  return {
    id: 'g',
    user_id: 'u',
    primary_activity_id: primary,
    primary_choice: choice,
    sport_question: null,
    confirmed: true,
    sport_type: null,
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    created_at: '2026-05-31T10:00:00Z',
    members: [member('a', 'Device A'), member('b', 'Device B')],
  }
}

const label = (choice: RecordingGroupPrimaryChoice) =>
  i18n.t(`workshopOperations.recordingGroup.primaryChoice.${choice}`)
const text = (key: string) => i18n.t(`workshopOperations.recordingGroup.${key}`)
const automaticButton = () => ({ name: i18n.t('workshopOperations.recordingGroup.chooseAutomatically') })

function renderPage(activities: ReactNode = <div data-testid="activities-page" />) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={['/groups/g']}>
        <Routes>
          <Route path="/groups/:groupId" element={<RecordingGroupPage />} />
          <Route path="/activities" element={activities} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return queryClient
}

describe('fusing from the detail page', () => {
  beforeEach(() => vi.clearAllMocks())
  const fuse = () => screen.queryByRole('button', { name: i18n.t('workshopOperations.fusion.title') })

  it('explains why a damaged group cannot be separated', async () => {
    const damaged = group('a', 'auto')
    damaged.separation = { action: 'blocked', connected_ids: [], release_ids: [], revert_results: [] }
    vi.mocked(fetchRecordingGroup).mockResolvedValue(damaged)
    renderPage()
    expect(await screen.findByText(text('separationBlocked'))).toBeVisible()
    expect(screen.queryByRole('button', { name: text('dissolveGroup') })).not.toBeInTheDocument()
  })

  it('retries release, uses the remaining group and follows its next action after reverting', async () => {
    const mixed = group('free', 'user')
    mixed.members.push({ ...member('free', 'Device C'), title: 'Other trip' })
    mixed.separation = { action: 'release', connected_ids: ['a', 'b'], release_ids: ['free'], revert_results: [] }
    const connected = group('b', 'auto')
    connected.separation = {
      action: 'revert',
      connected_ids: ['a', 'b'],
      release_ids: [],
      revert_results: [{ id: 'b', display_title: 'Combined ride', started_at: connected.members[1].started_at }],
    }
    vi.mocked(fetchRecordingGroup).mockResolvedValue(mixed)
    vi.mocked(releaseRecordings)
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'fusion_busy', status: 409 }))
      .mockResolvedValueOnce({ group: connected, released_ids: ['free'] })
    const client = renderPage()
    fireEvent.click(await screen.findByRole('button', { name: text('release') }))
    expect(screen.getByRole('dialog')).toHaveTextContent('Other trip')
    const confirm = () => screen.getByRole('button', { name: text('confirmRelease') })
    fireEvent.click(confirm())
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          title: 'Die Gruppen können gerade nicht geändert werden. Versuche es gleich noch einmal.',
        }),
      ),
    )
    await waitFor(() => expect(confirm()).toBeEnabled())
    vi.mocked(fetchRecordingGroup).mockResolvedValue(connected)
    fireEvent.click(confirm())
    const undo = await screen.findByRole('button', { name: /Combined ride/ })
    expect(releaseRecordings).toHaveBeenLastCalledWith('g', ['a', 'b', 'free'], ['free'])
    expect(client.getQueryData(['recording-group', 'g'])).toEqual(connected)
    expect(screen.queryByRole('button', { name: text('dissolveGroup') })).not.toBeInTheDocument()
    vi.mocked(fetchRecordingGroup).mockRejectedValue(new ApiError(404, '', { status: 404 }))
    fireEvent.click(undo)
    expect(screen.getByRole('dialog')).toHaveTextContent('Combined ride')
    fireEvent.click(
      within(screen.getByRole('dialog')).getByRole('button', { name: i18n.t('activityActions.revertFusion') }),
    )
    expect(await screen.findByTestId('activities-page')).toBeInTheDocument()
    expect(revertFusion).toHaveBeenCalledExactlyOnceWith('b')
    expect(dissolveRecordingGroup).not.toHaveBeenCalled()
  })

  it('is offered with two recordings that are not yet part of a fusion', async () => {
    vi.mocked(fetchRecordingGroup).mockResolvedValue(group('a', 'auto'))
    renderPage()
    await screen.findByRole('button', { name: text('dissolveGroup') })
    expect(fuse()).toBeInTheDocument()
    expect(screen.queryByText(i18n.t('workshopOperations.fusion.tooFewSources'))).not.toBeInTheDocument()
  })

  it('gives the reason instead when one of the two already went into a fusion', async () => {
    const team = group('a', 'auto')
    team.members[1] = { ...team.members[1], fusion_source_count: 1 }
    vi.mocked(fetchRecordingGroup).mockResolvedValue(team)
    renderPage()
    expect(await screen.findByText(i18n.t('workshopOperations.fusion.tooFewSources'))).toBeInTheDocument()
    expect(fuse()).not.toBeInTheDocument()
  })
})

describe('group sport on the detail page', () => {
  beforeEach(() => vi.clearAllMocks())

  const edit = () => screen.findByRole('button', { name: i18n.t('groupSport.edit') })
  const save = () => screen.getByRole('button', { name: i18n.t('groupSport.save') })

  it('explains why a new question replaces an open editor and moves focus to it', async () => {
    const team = group('a', 'auto')
    vi.mocked(fetchRecordingGroup).mockResolvedValue(team)
    const client = renderPage()
    fireEvent.click(await edit())
    fireEvent.change(screen.getByRole('combobox'), { target: { value: 'hiking:' } })
    const choices = ['walking', 'running'].map(sport_type => ({
      sport_type,
      sub_type: null,
      is_electric: false,
      is_indoor: false,
    }))
    vi.mocked(fetchRecordingGroup).mockResolvedValue({ ...team, sport_question: { choices, suggested: choices[0] } })
    await act(() => client.invalidateQueries({ queryKey: ['recording-group'] }))
    await waitFor(() => expect(screen.getByRole('group', { name: i18n.t('groupSport.question') })).toHaveFocus())
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ title: i18n.t('groupSport.newQuestion') }))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(setGroupSportType).not.toHaveBeenCalled()
  })

  it('can change just a modifier of the saved choice, even after an individual edit', async () => {
    const team = group('a', 'auto')
    team.members[0].sport_type = 'hiking'
    team.sport_type = 'cycling'
    team.sub_type = 'road'
    team.is_virtual = true
    vi.mocked(fetchRecordingGroup).mockResolvedValue(team)
    vi.mocked(setGroupSportType)
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'fusion_busy', status: 409 }))
      .mockResolvedValue(undefined)
    renderPage()
    fireEvent.click(await edit())
    expect(screen.getByRole('dialog')).toHaveAccessibleDescription(i18n.t('groupSport.scope'))
    expect(screen.getByRole('combobox')).toHaveValue('cycling:road')
    expect(screen.queryByRole('option', { name: 'Multisport' })).toBeNull()
    expect(screen.queryByRole('switch', { name: modifierLabel('is_virtual') })).toBeNull()
    const electric = screen.getByRole('switch', { name: modifierLabel('is_electric') })
    fireEvent.click(electric)
    fireEvent.click(save())
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ title: i18n.t('groupMerge.busy') })),
    )
    expect(electric).toBeChecked()
    save().focus()
    fireEvent.click(save())
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(async () => expect(await edit()).toHaveFocus())
    expect(setGroupSportType).toHaveBeenCalledTimes(2)
    expect(setGroupSportType).toHaveBeenLastCalledWith('g', {
      sport_type: 'cycling',
      sub_type: 'road',
      is_electric: true,
      is_indoor: false,
    })
  })

  it('falls back to the first single recording for a multisport primary and discards cancelled edits', async () => {
    const team = group('a', 'auto')
    team.members[0].sport_type = 'multisport'
    team.members[1].sub_type = 'mountain'
    vi.mocked(fetchRecordingGroup).mockResolvedValue(team)
    renderPage()
    fireEvent.click(await edit())
    expect(screen.getByRole('combobox')).toHaveValue('cycling:mountain')
    fireEvent.change(screen.getByRole('combobox'), { target: { value: 'running:' } })
    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.cancel') }))
    expect(setGroupSportType).not.toHaveBeenCalled()
    fireEvent.click(await edit())
    expect(screen.getByRole('combobox')).toHaveValue('cycling:mountain')
  })

  it('offers no group sport with only multisport recordings', async () => {
    const team = group('a', 'auto')
    for (const m of team.members) m.sport_type = 'multisport'
    vi.mocked(fetchRecordingGroup).mockResolvedValue(team)
    renderPage()
    await screen.findByText(label('auto'))
    expect(screen.queryByText(i18n.t('groupSport.edit'))).toBeNull()
  })

  it('preserves an explicit choice when a primary change reorders the same options', async () => {
    const team = group('a', 'user')
    const choices = ['walking', 'hiking', 'running'].map(sport_type => ({
      sport_type,
      sub_type: null,
      is_electric: false,
      is_indoor: false,
    }))
    vi.mocked(fetchRecordingGroup)
      .mockResolvedValueOnce({ ...team, sport_question: { choices, suggested: choices[0] } })
      .mockResolvedValue({
        ...group('b', 'auto'),
        sport_question: { choices: [...choices].reverse(), suggested: choices[2] },
      })
    renderPage()
    fireEvent.click((await screen.findAllByRole('radio'))[1])
    fireEvent.click(screen.getByRole('button', automaticButton()))
    await screen.findByText(label('auto'))
    expect(screen.getAllByRole('radio')[1]).toBeChecked()
    expect(screen.getByText(i18n.t('groupSport.unsaved'))).toBeInTheDocument()
    expect(setGroupSportType).not.toHaveBeenCalled()
  })

  it('keeps individual sports without asking again even when the recordings still differ', async () => {
    const team = group('a', 'auto')
    team.members[0].sport_type = 'walking'
    team.members[1].sport_type = 'hiking'
    const choices = team.members.map(({ sport_type }) => ({
      sport_type,
      sub_type: null,
      is_electric: false,
      is_indoor: false,
    }))
    vi.mocked(fetchRecordingGroup)
      .mockResolvedValueOnce({ ...team, sport_question: { choices, suggested: choices[1] } })
      .mockResolvedValue(team)
    renderPage()
    const radios = await screen.findAllByRole('radio')
    expect(radios[1]).toBeChecked()
    expect(screen.queryByText(i18n.t('groupSport.edit'))).toBeNull()
    const keep = screen.getByRole('button', { name: i18n.t('groupSport.keep') })
    keep.focus()
    fireEvent.click(keep)
    await waitFor(() => expect(screen.queryByRole('radio')).toBeNull())
    expect(keepGroupSports).toHaveBeenCalledExactlyOnceWith('g', choices)
    await waitFor(async () => expect(await edit()).toHaveFocus())
    fireEvent.click(await edit())
    expect(screen.getByRole('combobox')).toHaveValue('walking:')
    fireEvent.change(screen.getByRole('combobox'), { target: { value: 'hiking:' } })
    fireEvent.click(save())
    await waitFor(() => expect(setGroupSportType).toHaveBeenCalledWith('g', choices[1]))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getByRole('button', { name: i18n.t('workshopOperations.fusion.title') })).toBeEnabled()
  })
})

describe('RecordingGroupPage primary choice', () => {
  beforeEach(() => vi.clearAllMocks())

  it('shows an automatic choice without an action', async () => {
    vi.mocked(fetchRecordingGroup).mockResolvedValue(group('a', 'auto'))
    renderPage()
    expect(await screen.findByText(label('auto'))).toBeInTheDocument()
    expect(screen.queryByRole('button', automaticButton())).not.toBeInTheDocument()
    expect(screen.queryByText(text('chooseAutomaticallyHint'))).not.toBeInTheDocument()
  })

  it.each(['user', 'legacy'] as const)('hands a %s choice back to the rule', async choice => {
    vi.mocked(fetchRecordingGroup).mockResolvedValueOnce(group('a', choice)).mockResolvedValue(group('b', 'auto'))
    renderPage()
    expect(await screen.findByText(label(choice))).toBeInTheDocument()
    expect(screen.getByText(text('chooseAutomaticallyHint'))).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', automaticButton()))

    expect(await screen.findByText(label('auto'))).toBeInTheDocument()
    expect(setGroupPrimaryAuto).toHaveBeenCalledWith('g')
    expect(setGroupPrimary).not.toHaveBeenCalled()
    expect(addToast).toHaveBeenCalledWith({
      type: 'success',
      title: i18n.t('workshopOperations.recordingGroup.toasts.primaryAutomatic'),
    })
  })

  it('marks a picked recording as chosen by the user at once', async () => {
    vi.mocked(fetchRecordingGroup).mockResolvedValue(group('a', 'auto'))
    vi.mocked(setGroupPrimary).mockReturnValueOnce(new Promise(() => {}))
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: i18n.t('workshopOperations.recordingGroup.setPrimary') }))
    expect(await screen.findByText(label('user'))).toBeInTheDocument()
    expect(setGroupPrimary).toHaveBeenCalledWith('g', 'b')
  })

  it('keeps the choice when the change fails', async () => {
    vi.mocked(fetchRecordingGroup).mockResolvedValue(group('a', 'user'))
    vi.mocked(setGroupPrimaryAuto).mockRejectedValueOnce(new Error('offline'))
    renderPage()
    fireEvent.click(await screen.findByRole('button', automaticButton()))
    await waitFor(() => expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    expect(screen.getByText(label('user'))).toBeInTheDocument()
  })

  it('names the result of a fusion instead of a choice of the user', async () => {
    const fused = group('a', 'user')
    fused.members[0].is_fused = true
    vi.mocked(fetchRecordingGroup).mockResolvedValue(fused)
    renderPage()
    expect(await screen.findByText(text('primaryChoice.fused'))).toBeInTheDocument()
    expect(screen.queryByText(label('user'))).not.toBeInTheDocument()
    expect(screen.getByRole('button', automaticButton())).toBeInTheDocument()
  })

  it('stays when the group can be neither dissolved nor reloaded', async () => {
    vi.mocked(fetchRecordingGroup).mockResolvedValueOnce(group('a', 'user')).mockRejectedValue(new Error('offline'))
    vi.mocked(dissolveRecordingGroup).mockRejectedValueOnce(new Error('offline'))
    const queryClient = renderPage()
    fireEvent.click(await screen.findByRole('button', { name: text('dissolveGroup') }))
    fireEvent.click(screen.getByRole('button', { name: text('confirmDissolveYes') }))
    await waitFor(() => expect(queryClient.getQueryState(['recording-group', 'g'])?.status).toBe('error'))
    await waitFor(() => expect(screen.getByRole('button', { name: text('confirmDissolveYes') })).toBeEnabled())
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(screen.getByText(label('user'))).toBeInTheDocument()
    expect(screen.queryByText(text('loadFailed'))).not.toBeInTheDocument()
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' }))
  })

  it.each([
    ['the first request fails', new Error('offline')],
    ['the group does not exist', new ApiError(404, '', { status: 404 })],
  ])('shows only the load error when %s', async (_name, error) => {
    vi.mocked(fetchRecordingGroup).mockRejectedValue(error)
    renderPage()
    expect(await screen.findByText(text('loadFailed'))).toBeInTheDocument()
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })

  const busy = new ApiError(409, '', { status: 409, code: 'fusion_busy' })

  it.each([
    [
      'primary',
      () => {
        vi.mocked(setGroupPrimaryAuto).mockRejectedValueOnce(busy)
        fireEvent.click(screen.getByRole('button', automaticButton()))
      },
    ],
    [
      'dissolve',
      () => {
        vi.mocked(dissolveRecordingGroup).mockRejectedValueOnce(busy)
        fireEvent.click(screen.getByRole('button', { name: text('dissolveGroup') }))
        fireEvent.click(screen.getByRole('button', { name: text('confirmDissolveYes') }))
      },
    ],
  ])('explains that another fusion is running: %s', async (_name, act) => {
    vi.mocked(fetchRecordingGroup).mockResolvedValue(group('a', 'user'))
    renderPage()
    await screen.findByText(label('user'))
    act()
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith({
        type: 'error',
        title: i18n.t('fusionGroupContext.toasts.fusionInProgressTitle'),
        message: i18n.t('fusionGroupContext.toasts.fusionInProgressMessage'),
        duration: 0,
      }),
    )
  })

  it('leaves for the activities once the group is dissolved', async () => {
    vi.mocked(dissolveRecordingGroup).mockResolvedValueOnce(undefined)
    vi.mocked(fetchRecordingGroup).mockResolvedValue(group('a', 'auto'))
    const queryClient = renderPage()
    fireEvent.click(await screen.findByRole('button', { name: text('dissolveGroup') }))
    expect(screen.getByText(text('dissolveWithoutFusion'))).toBeInTheDocument()
    expect(dissolveRecordingGroup).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: text('confirmDissolveYes') }))
    expect(await screen.findByTestId('activities-page')).toBeInTheDocument()
    expect(dissolveRecordingGroup).toHaveBeenCalledWith('g')
    expect(addToast).toHaveBeenCalledWith({ type: 'success', title: text('toasts.groupDissolved') })
    // The refresh has marked the group as outdated without asking for it again.
    await waitFor(() => expect(queryClient.getQueryState(['recording-group', 'g'])?.isInvalidated).toBe(true))
    expect(fetchRecordingGroup).toHaveBeenCalledTimes(1)
  })

  it('cannot dissolve the group again while the activities are loading', async () => {
    vi.mocked(dissolveRecordingGroup).mockResolvedValueOnce(undefined)
    vi.mocked(fetchRecordingGroup).mockResolvedValue(group('a', 'auto'))
    const NeverLoaded = lazy(() => new Promise<never>(() => {}))
    const queryClient = renderPage(<NeverLoaded />)
    const dissolveGroup = await screen.findByRole('button', { name: text('dissolveGroup') })
    fireEvent.click(dissolveGroup)
    fireEvent.click(screen.getByRole('button', { name: text('confirmDissolveYes') }))
    await waitFor(() => expect(queryClient.getQueryState(['recording-group', 'g'])?.isInvalidated).toBe(true))
    expect(dissolveGroup).toBeVisible()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    fireEvent.click(dissolveGroup)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(dissolveRecordingGroup).toHaveBeenCalledTimes(1)
  })
})
