import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, renderHook, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, apiClient } from '@/api/client'
import type { RecordingCases } from '@/api/importWizard'
import type { GroupPage } from '@/api/recordingGroups'
import { useOpenCaseCount } from '@/lib/useOpenCaseCount'
import { i18n } from '@/i18n/i18n'
import { decision, group, queueEntry, queueOf, recording, side } from './fusionQueue.test-support'
import QueueJumpLinks from '@/components/fusion/QueueJumpLinks'
import FusionQueuePage from './FusionQueuePage'

const addToast = vi.fn()
const clearGroup = vi.fn()
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast, clearGroup }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))

const cases = vi.fn<() => Promise<RecordingCases>>()
const questions = vi.fn<(offset: number) => Promise<GroupPage>>()
const overview = vi.fn<(offset: number) => Promise<GroupPage>>()
const post = vi.fn<(path: string, body: unknown) => Promise<unknown>>()
const failure = new Error('offline')
const conflict = (code = 'groups_changed') => new ApiError(409, '', { status: 409, code })
const one = side('one', recording('a'), recording('b'))
const two = side('two', recording('c'), recording('d'))
const merge = decision(one, two)
const withoutPrimary = decision({ ...one, recordings: [recording('x')] }, two)
const multi = JSON.stringify({
  type: 'MultiLineString',
  coordinates: [
    [
      [1, 2],
      [2, 3],
    ],
    [
      [4, 5],
      [5, 6],
    ],
  ],
})
const fresh = decision(
  side('one', ...one.recordings, recording('e', { track_geojson: multi, started_at: '2026-05-31T09:15:00Z' })),
  side('two', recording('f'), recording('g')),
)
fresh.pairs[0].overlap_percent = 92

function Location() {
  const location = useLocation()
  const navigate = useNavigate()
  return (
    <>
      <output>{location.pathname + location.search}</output>
      <button onClick={() => navigate(-1)}>back</button>
    </>
  )
}
function show(entry = '/workshop/fusion') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[entry]}>
        <FusionQueuePage />
        <Location />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}
const label = (key: string) => i18n.t('workshopOperations.fusionQueue.' + key)
const button = (key: string) => screen.getByRole('button', { name: label(key) })
const dialog = () => within(screen.getByRole('dialog'))
const confirm = () => dialog().getByRole('button', { name: label('mergeGroups') })
const heading = () => screen.getByRole('heading', { name: /Zu entscheiden/ })
const submit = () => fireEvent.click(confirm())
const retry = () => screen.getByRole('button', { name: i18n.t('common.retry') })

async function openMerge() {
  const client = show()
  const trigger = await screen.findByRole('button', { name: label('mergeGroups') })
  trigger.focus()
  fireEvent.click(trigger)
  return { client, trigger }
}

beforeEach(async () => {
  vi.resetAllMocks()
  await i18n.changeLanguage('de')
  cases.mockResolvedValue(queueOf(merge))
  overview.mockResolvedValue({ groups: [], total: 0 })
  post.mockResolvedValue({ id: 'one', primary_activity_id: 'a' })
  vi.mocked(apiClient).mockImplementation(async (path, options) => {
    if (path === '/fusion-queue/cases?limit=100' || path === '/fusion-queue/cases?limit=0&trigger=debounced')
      return cases()
    if (path.startsWith('/recording-groups/overview?') && path.endsWith('&sport_question=true')) {
      return questions(Number(new URLSearchParams(path.split('?')[1]).get('offset')))
    }
    if (path.startsWith('/recording-groups/overview?limit=50&offset='))
      return overview(Number(path.split('offset=')[1]))
    if (options?.method === 'POST' || options?.method === 'PATCH') return post(path, options.body)
    throw Error('unexpected read ' + path)
  })
})

const cycling = { sport_type: 'cycling', sub_type: null, is_electric: false, is_indoor: false }
const mountain = { ...cycling, sub_type: 'mountain' }
const road = { ...cycling, sub_type: 'road', is_electric: true, is_indoor: true }
const choices = [mountain, road, cycling]
function questionedGroup(id = 'team') {
  return {
    ...group(
      id,
      recording(id + 'a', { is_primary: true }),
      recording(id + 'b', { ...road, is_virtual: true }),
      recording(id + 'c', mountain),
    ),
    sport_question: { choices, suggested: { ...cycling } },
  }
}

describe('recording group jump links', () => {
  const links = () => within(screen.getByRole('navigation')).getAllByRole('link')

  it('uses the heading totals and focuses each linked heading without fetching again', async () => {
    cases.mockResolvedValue({ ...queueOf(merge), total: 132, sport_question_count: 7 })
    questions.mockResolvedValue({ total: 6, groups: [questionedGroup()] })
    overview.mockResolvedValue({ total: 120, groups: [group('other', recording('newest'))] })
    show('/workshop/fusion?view=list')
    await screen.findByRole('link', { name: 'Sportart klären 6' })
    const headings = screen.getAllByRole('heading', { level: 2 })
    expect(links().map(link => link.textContent)).toEqual([
      'Zu entscheiden 132',
      'Sportart klären 6',
      'Zusammengefasst 120',
    ])
    for (const [index, link] of links().entries()) {
      expect(link).toHaveAccessibleName(headings[index].textContent!)
      expect(link).toHaveAttribute('href', '/workshop/fusion?view=list#' + headings[index].id)
      fireEvent.click(link)
      await waitFor(() => expect(headings[index]).toHaveFocus())
    }
    expect(cases).toHaveBeenCalledOnce()
    expect(questions).toHaveBeenCalledOnce()
    expect(overview).toHaveBeenCalledOnce()
  })

  it('omits absent sections and distinguishes unknown or failed totals from zero', async () => {
    cases.mockResolvedValue(queueOf())
    overview.mockRejectedValue(failure)
    show()
    expect(links().map(link => link.textContent)).toEqual(['Zu entscheiden', 'Zusammengefasst'])
    await screen.findByRole('alert')
    expect(links().map(link => link.textContent)).toEqual(['Zu entscheiden 0', 'Zusammengefasst'])
  })

  it('has no navigation when only one section is available', () => {
    render(
      <MemoryRouter>
        <QueueJumpLinks sections={[{ id: 'only', label: 'Only section' }]} />
      </MemoryRouter>,
    )
    expect(screen.queryByRole('navigation')).toBeNull()
  })

  it('returns focus from inside a section to its link when going back', async () => {
    cases.mockResolvedValue(queueOf(merge))
    show()
    await screen.findByRole('link', { name: 'Zu entscheiden 1' })
    fireEvent.click(links()[0])
    const dismiss = button('dismiss')
    dismiss.focus()
    fireEvent.click(screen.getByRole('button', { name: 'back' }))
    await waitFor(() => expect(links()[0]).toHaveFocus())
  })

  it('does not jump again when a section disappears and returns', async () => {
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 1 })
    questions.mockResolvedValue({ total: 1, groups: [questionedGroup()] })
    const client = show('/workshop/fusion#sport-questions-heading')
    await waitFor(() => expect(screen.getByRole('heading', { name: 'Sportart klären 1' })).toHaveFocus())
    act(() => client.setQueryData(['fusion-queue'], { ...queueOf(), sport_question_count: 0 }))
    await waitFor(() => expect(screen.queryByRole('heading', { name: /Sportart klären/ })).toBeNull())
    act(() => client.setQueryData(['fusion-queue'], { ...queueOf(), sport_question_count: 1 }))
    expect(await screen.findByRole('heading', { name: /Sportart klären/ })).not.toHaveFocus()
  })

  it('cancels a pending fragment jump when the user has moved on', async () => {
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 1 })
    questions.mockResolvedValue({ total: 1, groups: [questionedGroup()] })
    show('/workshop/fusion#sport-questions-heading')
    fireEvent.keyDown(document, { key: 'Tab' })
    const refresh = screen.getByRole('button', { name: i18n.t('workshopOperations.duplicateReview.refreshList') })
    refresh.focus()
    await screen.findByRole('heading', { name: 'Sportart klären 1' })
    expect(refresh).toHaveFocus()
  })

  it('opens a fragment once the question heading appears and leaves later focus alone', async () => {
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 1 })
    questions.mockRejectedValue(failure)
    const client = show('/workshop/fusion#sport-questions-heading')
    await screen.findByRole('alert')
    expect(screen.getByRole('heading', { name: 'Sportart klären' })).toHaveFocus()
    expect(links()[1]).toHaveAccessibleName('Sportart klären')
    const refresh = screen.getByRole('button', { name: i18n.t('workshopOperations.duplicateReview.refreshList') })
    refresh.focus()
    questions.mockResolvedValue({ total: 1, groups: [questionedGroup()] })
    await act(() => client.invalidateQueries({ queryKey: ['recording-groups'] }))
    await screen.findByRole('link', { name: 'Sportart klären 1' })
    expect(refresh).toHaveFocus()
  })
})

describe('group sport answers', () => {
  const save = () => screen.getByRole('button', { name: i18n.t('groupSport.save') })
  const keep = () => screen.getByRole('button', { name: i18n.t('groupSport.keep') })
  beforeEach(() => {
    overview.mockResolvedValue({ total: 1, groups: [questionedGroup()] })
  })

  it('only asks on the group and keeps the suggestion out of the editor', async () => {
    show()
    const radios = await screen.findAllByRole('radio')
    expect(radios).toHaveLength(3)
    expect(radios[2]).toBeChecked()
    expect(radios[1]).toHaveAccessibleName(/Rennrad.*E-Antrieb.*Indoor/)
    expect(screen.getByText(i18n.t('groupSport.suggested'))).toBeInTheDocument()
    expect(within(screen.getByRole('region', { name: /Zu entscheiden/ })).queryByRole('radio')).toBeNull()
    fireEvent.click(button('merge'))
    expect(screen.getByText('/fusion?group=team')).toBeInTheDocument()
    expect(post).not.toHaveBeenCalled()
  })

  it('takes an unsaved, explicit selection into the editor', async () => {
    show()
    fireEvent.click(await screen.findByRole('radio', { name: /Rennrad/ }))
    fireEvent.click(button('merge'))
    expect(
      screen.getByText('/fusion?group=team&sport_type=cycling&sub_type=road&is_electric=true&is_indoor=true'),
    ).toBeInTheDocument()
    expect(post).not.toHaveBeenCalled()
  })

  it('saves the suggestion only on request, then refreshes activities, import questions and counts', async () => {
    const client = show()
    const keys = ['recording-groups-badge', 'activity', 'import-queue', 'import-queue-count', 'recording-group-members']
    for (const key of keys) client.setQueryData([key, 'cached'], {})
    await screen.findByRole('radio', { name: /Rennrad/ })
    overview.mockResolvedValue({
      total: 1,
      groups: [group('team', recording('a'), recording('b', { is_virtual: true }))],
    })
    fireEvent.click(save())
    await waitFor(() => expect(screen.queryByRole('radio')).toBeNull())
    expect(post).toHaveBeenCalledExactlyOnceWith('/recording-groups/team/sport-type', cycling)
    expect(vi.mocked(apiClient).mock.calls.find(([path]) => path.endsWith('/sport-type'))?.[1]?.method).toBe('PATCH')
    for (const key of keys) expect(client.getQueryState([key, 'cached'])?.isInvalidated).toBe(true)
    await waitFor(() => expect(button('merge')).toBeEnabled())
  })

  it('keeps the selection while busy and locks all actions during the retry', async () => {
    post.mockRejectedValueOnce(conflict('fusion_busy')).mockReturnValueOnce(new Promise(() => {}))
    show()
    const chosen = await screen.findByRole('radio', { name: /Rennrad/ })
    fireEvent.click(chosen)
    fireEvent.click(save())
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ title: i18n.t('groupMerge.busy') })),
    )
    expect(chosen).toBeChecked()
    expect(overview).toHaveBeenCalledTimes(1)
    fireEvent.click(save())
    await waitFor(() => expect(post).toHaveBeenCalledTimes(2))
    expect(post).toHaveBeenLastCalledWith('/recording-groups/team/sport-type', road)
    for (const action of within(screen.getByRole('region', { name: /Zusammengefasst/ })).getAllByRole('button'))
      expect(action).toBeDisabled()
  })

  it('removes a group that was dissolved before answering', async () => {
    post.mockRejectedValueOnce(new ApiError(404, ''))
    show()
    await screen.findByRole('radio', { name: /Rennrad/ })
    overview.mockResolvedValue({ total: 0, groups: [] })
    fireEvent.click(keep())
    await waitFor(() => expect(screen.queryByRole('radio')).toBeNull())
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' }))
  })

  it('keeps an unsaved choice that is still offered when the options change', async () => {
    const client = show()
    fireEvent.click(await screen.findByRole('radio', { name: /Rennrad/ }))
    const reload = async (offered: typeof choices) => {
      overview.mockResolvedValue({
        total: 1,
        groups: [{ ...questionedGroup(), sport_question: { choices: offered, suggested: mountain } }],
      })
      await act(() => client.invalidateQueries({ queryKey: ['recording-groups'] }))
      await waitFor(() => expect(screen.getAllByRole('radio')).toHaveLength(offered.length))
    }
    await reload([mountain, road])
    expect(screen.getByRole('radio', { name: /Rennrad/ })).toBeChecked()
    expect(screen.getByText(i18n.t('groupSport.unsaved'))).toBeInTheDocument()
    await reload([mountain, cycling, { ...cycling, sub_type: 'gravel' }])
    expect(screen.getAllByRole('radio')[0]).toBeChecked()
    expect(screen.getByText(i18n.t('groupSport.suggested'))).toBeInTheDocument()
  })

  it('sends exactly the displayed choices and reloads a changed question', async () => {
    post.mockRejectedValueOnce(conflict())
    show()
    fireEvent.click(await screen.findByRole('radio', { name: /Rennrad/ }))
    overview.mockResolvedValue({
      total: 1,
      groups: [{ ...questionedGroup(), sport_question: { choices: [mountain, road], suggested: mountain } }],
    })
    fireEvent.click(keep())
    await waitFor(() => expect(screen.getAllByRole('radio')).toHaveLength(2))
    expect(screen.getAllByRole('radio')[0]).toBeChecked()
    expect(post).toHaveBeenCalledExactlyOnceWith('/recording-groups/team/keep-sports', { choices })
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ title: i18n.t('recordingCards.changed') }))
  })
})

describe('sport question list', () => {
  const section = () => screen.getByRole('region', { name: /Sportart klären/ })
  const keep = () => within(section()).getAllByRole('button', { name: i18n.t('groupSport.keep') })[0]
  it('only counts cases in the activity and import badge', async () => {
    cases.mockResolvedValue({ ...queueOf(merge), sport_question_count: 7 })
    const client = new QueryClient()
    const { result } = renderHook(useOpenCaseCount, {
      wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
    })
    await waitFor(() => expect(result.current.data).toBe(1))
  })

  it('loads older questions independently of all groups and keeps the separate totals', async () => {
    cases.mockResolvedValue({ ...queueOf(merge), sport_question_count: 51 })
    overview.mockResolvedValue({ total: 120, groups: [group('other', recording('newest'))] })
    questions.mockImplementation(async offset => ({ total: 51, groups: [questionedGroup('old' + offset)] }))
    show()
    await screen.findByText('Recording old0b')
    expect(heading()).toHaveTextContent('Zu entscheiden 1')
    expect(section()).toHaveAccessibleName('Sportart klären 51')
    expect(screen.getByRole('heading', { name: /Zusammengefasst/ })).toHaveTextContent('120')
    fireEvent.click(within(section()).getByRole('button', { name: i18n.t('recordingCards.more') }))
    await screen.findByText('Recording old50b')
    expect(questions.mock.calls.flat()).toEqual([0, 50])
    expect(overview.mock.calls.flat()).toEqual([0])
  })

  it('locks both copies of a group until the answer returns and restores focus after the last question', async () => {
    let finish!: () => void
    const team = questionedGroup()
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 1 })
    questions.mockResolvedValue({ total: 1, groups: [team] })
    overview.mockResolvedValue({ total: 1, groups: [team] })
    post.mockReturnValueOnce(
      new Promise<void>(resolve => {
        finish = resolve
      }),
    )
    show()
    await waitFor(() => expect(screen.getAllByRole('radio')).toHaveLength(6))
    keep().focus()
    fireEvent.click(keep())
    await waitFor(() => expect(post).toHaveBeenCalledOnce())
    for (const action of screen.getAllByRole('button', { name: label('merge') })) expect(action).toBeDisabled()
    questions.mockResolvedValue({ total: 0, groups: [] })
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 0 })
    overview.mockResolvedValue({ total: 1, groups: [{ ...team, sport_question: null }] })
    finish()
    await waitFor(() => expect(screen.queryByRole('region', { name: /Sportart klären/ })).toBeNull())
    expect(screen.getByRole('heading', { name: /Zusammengefasst/ })).toHaveFocus()
    await waitFor(() => expect(screen.queryByRole('radio')).toBeNull())
    expect(screen.getByText('Recording teamb')).toBeInTheDocument()
  })

  it('shares choices across both views and keeps them when a preceding card is removed', async () => {
    const one = questionedGroup('one')
    const two = questionedGroup('two')
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 2 })
    questions.mockResolvedValue({ total: 2, groups: [one, two] })
    overview.mockResolvedValue({ total: 1, groups: [two] })
    show()
    await waitFor(() => expect(screen.getAllByRole('radio')).toHaveLength(9))
    const roads = () => screen.getAllByRole('radio', { name: /Rennrad/ })
    fireEvent.click(roads()[1])
    expect(roads()[2]).toBeChecked()
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 1 })
    questions.mockResolvedValue({ total: 1, groups: [questionedGroup('two')] })
    keep().focus()
    fireEvent.click(keep())
    await waitFor(() => expect(roads()).toHaveLength(2))
    expect(roads()[0]).toBeChecked()
    expect(roads()[0]).toHaveFocus()
    expect(roads()[1]).toBeChecked()
    fireEvent.click(screen.getAllByRole('button', { name: label('merge') })[1])
    expect(
      screen.getByText('/fusion?group=two&sport_type=cycling&sub_type=road&is_electric=true&is_indoor=true'),
    ).toBeInTheDocument()
  })

  it('focuses the next question in place, or the preceding one at the end', async () => {
    const groups = ['one', 'two', 'three'].map(questionedGroup)
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 3 })
    questions.mockResolvedValue({ total: 3, groups })
    show()
    await screen.findByText('Recording threeb')
    for (const index of [2, 0]) {
      const current = within(section()).getAllByRole('button', { name: i18n.t('groupSport.keep') })[1]
      const target = within(section()).getAllByRole('article')[index]
      const expected = within(target).getByRole('radio', { checked: true })
      const remaining = index === 2 ? [groups[0], groups[2]] : [groups[0]]
      cases.mockResolvedValue({ ...queueOf(), sport_question_count: remaining.length })
      questions.mockResolvedValue({ total: remaining.length, groups: remaining })
      current.focus()
      fireEvent.click(current)
      await waitFor(() => expect(expected).toHaveFocus())
    }
  })

  it('keeps focus on a card that stays while other lists are still loading', async () => {
    const groups = [questionedGroup('one'), questionedGroup('two')]
    overview.mockResolvedValue({ total: 2, groups })
    show()
    await screen.findByText('Recording twob')
    const card = within(screen.getByRole('region', { name: /Zusammengefasst/ })).getAllByRole('article')[1]
    let finish!: () => void
    const loading = new Promise<RecordingCases>(resolve => {
      finish = () => resolve(queueOf())
    })
    cases.mockReturnValue(loading)
    overview.mockResolvedValue({ total: 2, groups: [groups[0], { ...groups[1], sport_question: null }] })
    const answer = within(card).getByRole('button', { name: i18n.t('groupSport.keep') })
    answer.focus()
    fireEvent.click(answer)
    await waitFor(() => expect(within(card).queryByRole('radio')).toBeNull())
    expect(document.body).toHaveFocus()
    finish()
    const stays = within(card).getByRole('button', { name: i18n.t('workshopOperations.duplicateReview.viewGroup') })
    await waitFor(() => expect(stays).toHaveFocus())
  })

  it('follows the next question when an earlier card has already gone', async () => {
    const groups = ['one', 'two', 'three', 'four'].map(id => questionedGroup(id))
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 4 })
    questions.mockResolvedValue({ total: 4, groups })
    const client = show()
    await screen.findByText('Recording fourb')
    const cards = within(section()).getAllByRole('article')
    const answer = within(cards[1]).getByRole('button', { name: i18n.t('groupSport.keep') })
    answer.focus()
    questions.mockResolvedValue({ total: 3, groups: groups.slice(1) })
    await act(() => client.invalidateQueries({ queryKey: ['recording-groups'] }))
    await waitFor(() => expect(cards[0]).not.toBeInTheDocument())
    expect(answer).toHaveFocus()
    questions.mockResolvedValue({ total: 2, groups: groups.slice(2) })
    fireEvent.click(answer)
    await waitFor(() => expect(within(cards[2]).getByRole('radio', { checked: true })).toHaveFocus())
  })

  it('keeps focus in the question section while other questions remain', async () => {
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 2 })
    questions.mockResolvedValue({ total: 2, groups: [questionedGroup('one'), questionedGroup('two')] })
    show()
    await screen.findByText('Recording oneb')
    cases.mockResolvedValue({ ...queueOf(), sport_question_count: 1 })
    questions.mockResolvedValue({ total: 1, groups: [questionedGroup('two')] })
    keep().focus()
    fireEvent.click(keep())
    await waitFor(() => expect(within(section()).getByRole('radio', { checked: true })).toHaveFocus())
    expect(screen.queryByText('Recording oneb')).toBeNull()
  })
})

describe('recording decisions', () => {
  it('creates a group, locks all answers through reload and links to the group', async () => {
    let resolve!: (page: RecordingCases) => void
    const read = new Promise<RecordingCases>(done => {
      resolve = done
    })
    cases.mockResolvedValueOnce(queueOf(queueEntry, merge)).mockReturnValueOnce(read)
    const client = show()
    await screen.findByText('Morning Ride')
    expect(screen.getByRole('article', { name: /Morning Ride.*Device Track/ })).toBeInTheDocument()
    expect(screen.getByRole('article', { name: /Recording a.*Recording c/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: label('merge') })).not.toBeInTheDocument()
    client.setQueryData(['activity', 'activity-a'], {})
    fireEvent.click(button('groupOnly'))
    await waitFor(() => expect(cases).toHaveBeenCalledTimes(2))
    expect(post).toHaveBeenCalledWith('/recording-groups', { activity_ids: ['activity-a', 'activity-b'] })
    for (const b of within(screen.getByRole('region', { name: /Zu entscheiden/ })).getAllByRole('button'))
      expect(b).toBeDisabled()
    resolve(queueOf(merge))
    await waitFor(() => expect(button('mergeGroups')).toBeEnabled())
    expect(client.getQueryState(['activity', 'activity-a'])?.isInvalidated).toBe(true)
    expect(heading()).toHaveFocus()
    act(() => addToast.mock.calls[0][0].action.onClick())
    expect(screen.getByText('/activities/group/one')).toBeInTheDocument()
  })

  it('leaves focus with the user during a slow answer', async () => {
    let finish!: (page: RecordingCases) => void
    cases.mockReturnValueOnce(Promise.resolve(queueOf(queueEntry))).mockReturnValueOnce(
      new Promise<RecordingCases>(resolve => {
        finish = resolve
      }),
    )
    show()
    await screen.findByText('Morning Ride')
    fireEvent.click(button('dismiss'))
    await waitFor(() => expect(cases).toHaveBeenCalledTimes(2))
    const refresh = screen.getByText(i18n.t('workshopOperations.duplicateReview.refreshList'))
    refresh.focus()
    finish(queueOf())
    await screen.findByText(label('noGpsPairs'))
    expect(refresh).toHaveFocus()
  })

  it('joins once for three pairs in both orientations and checks all shown members again after a conflict', async () => {
    const join = decision(side(null, recording('single')), side('team', recording('a'), recording('b'), recording('c')))
    join.pairs[1] = { activity_id_a: 'b', activity_id_b: 'single', overlap_percent: 98 }
    cases
      .mockResolvedValueOnce(queueOf(join))
      .mockResolvedValueOnce(
        queueOf(decision(join.sides[0], side('team', ...join.sides[1].recordings, recording('d')))),
      )
      .mockResolvedValue(queueOf())
    post.mockRejectedValueOnce(conflict()).mockResolvedValue({ status: 'ok' })
    show()
    await screen.findByText('Recording single')
    expect(screen.getAllByRole('article')).toHaveLength(1)
    expect(screen.getByRole('link', { name: 'Gruppe' })).toHaveAttribute('href', '/activities/group/team')
    fireEvent.click(button('groupOnly'))
    await screen.findByText('Recording d')
    expect(post).toHaveBeenCalledExactlyOnceWith('/recording-groups/team/members', {
      activity_id: 'single',
      activity_ids: ['a', 'b', 'c'],
    })
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ title: i18n.t('recordingCards.changed') }))
    fireEvent.click(button('groupOnly'))
    await screen.findByText(label('noGpsPairs'))
    expect(post).toHaveBeenLastCalledWith('/recording-groups/team/members', {
      activity_id: 'single',
      activity_ids: ['a', 'b', 'c', 'd'],
    })
    expect(heading()).toHaveFocus()
  })

  it.each([
    ['multisport_leg', 'multisportLegMessage'],
    ['fusion_source', 'fusionSourceMessage'],
    [undefined, 'alreadyInOtherGroupMessage'],
  ])('explains a rejected join with code %s and offers the refreshed decision', async (code, message) => {
    cases.mockResolvedValue(queueOf(decision(side(null, recording('single')), one)))
    post.mockRejectedValueOnce(new ApiError(409, '', { status: 409, code }))
    show()
    await screen.findByText('Recording single')
    fireEvent.click(button('groupOnly'))
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'error', message: i18n.t(`fusionGroupContext.toasts.${message}`) }),
      ),
    )
    expect(cases).toHaveBeenCalledTimes(2)
    expect(button('groupOnly')).toBeEnabled()
  })

  it('explains that a recording joined another group before a new group was created', async () => {
    cases.mockResolvedValue(queueOf(queueEntry))
    post.mockRejectedValueOnce(new ApiError(409, '', { status: 409 }))
    show()
    await screen.findByText('Morning Ride')
    fireEvent.click(button('groupOnly'))
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(
        expect.objectContaining({ message: i18n.t('fusionGroupContext.toasts.alreadyInOtherGroupMessage') }),
      ),
    )
  })

  it('keeps focus on a busy join and avoids assuming another fusion is running', async () => {
    cases.mockResolvedValue(queueOf(decision(side(null, recording('single')), one)))
    post.mockRejectedValueOnce(conflict('fusion_busy'))
    show()
    await screen.findByText('Recording single')
    fireEvent.click(button('groupOnly'))
    await waitFor(() => expect(button('groupOnly')).toHaveFocus())
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error', title: i18n.t('groupMerge.busy') }))
  })

  it('names each blocked recording and links its own activity by display title', async () => {
    cases.mockResolvedValue(
      queueOf({
        ...queueEntry,
        blocked: true,
        blockers: [
          {
            recording_id: 'activity-a',
            reason: 'multisport_leg',
            activity: { id: 'one', title: 'Source', display_title: 'Morning race' },
          },
          {
            recording_id: 'activity-b',
            reason: 'fusion_source',
            activity: { id: 'two', title: null, title_auto: 'Lake loop' },
          },
        ],
      }),
    )
    show()
    const leg = await screen.findByRole('link', { name: 'Morning race' })
    expect(leg).toHaveAttribute('href', '/activities/one')
    expect(leg.closest('p')).toHaveTextContent(/Morning Ride.*Multisport.*Morning race/)
    const source = screen.getByRole('link', { name: 'Lake loop' })
    expect(source).toHaveAttribute('href', '/activities/two')
    expect(source.closest('p')).toHaveTextContent(/Device Track.*Lake loop.*zusammengeführt/)
    expect(button('dismiss')).toBeEnabled()
  })
  it('tells recordings with the same title apart', async () => {
    const twin = (id: string, recording_device_name: string) => recording(id, { title: 'Ride', recording_device_name })
    cases.mockResolvedValue(
      queueOf({
        ...decision(side(null, twin('a', 'Watch')), side(null, twin('b', 'Bike computer'))),
        blocked: true,
        blockers: [{ recording_id: 'b', reason: 'multisport_leg', activity: null }],
      }),
    )
    show()
    const message = await screen.findByText(/gehört zu einer Multisport-Aktivität/)
    const [first, second] = screen.getAllByRole('listitem')
    expect(first).toHaveTextContent('Watch')
    expect(first).not.toContainElement(message)
    expect(second).toHaveTextContent('Bike computer')
    expect(second).toContainElement(message)
  })
  it.each([
    ['distance', { distance_m: 31000 }, { distance_m: 42000 }, '42.00 km'],
    ['elevation gain', { elevation_gain_m: 310 }, { elevation_gain_m: 420 }, '420 m'],
  ])('points at the tile with the other %s when title, device and start match', async (_, first, second, detail) => {
    const twin = (id: string, values: object) =>
      recording(id, { title: 'Ride', recording_device_name: 'Watch', ...values })
    cases.mockResolvedValue(
      queueOf({
        ...decision(side(null, twin('a', first)), side(null, twin('b', second))),
        blocked: true,
        blockers: [{ recording_id: 'b', reason: 'multisport_leg', activity: null }],
      }),
    )
    show()
    const message = await screen.findByText(/gehört zu einer Multisport-Aktivität/)
    const [firstTile, secondTile] = screen.getAllByRole('listitem')
    expect(firstTile).not.toHaveTextContent(detail)
    expect(firstTile).not.toContainElement(message)
    expect(secondTile).toHaveTextContent(detail)
    expect(secondTile).toContainElement(message)
  })
  it('places the explanation inside the exact blocked tile even when both previews look identical', async () => {
    const twin = (id: string) => recording(id, { title: 'Ride', recording_device_name: 'Watch', elevation_gain_m: 100 })
    cases.mockResolvedValue(
      queueOf({
        ...decision(side(null, twin('a')), side(null, twin('b'))),
        blocked: true,
        blockers: [{ recording_id: 'b', reason: 'multisport_leg', activity: null }],
      }),
    )
    show()
    const reason = /gehört zu einer Multisport-Aktivität/
    await screen.findByText(reason)
    const tiles = screen.getAllByRole('listitem')
    expect(tiles).toHaveLength(2)
    const [first, second] = tiles
    expect(within(first).queryByText(reason)).not.toBeInTheDocument()
    expect(within(second).getByText(reason)).toBeInTheDocument()
  })

  it('associates the explanation with the right tile across two sides of a comparison', async () => {
    cases.mockResolvedValue(
      queueOf({
        ...merge,
        blocked: true,
        blockers: [{ recording_id: 'd', reason: 'fusion_source', activity: null }],
      }),
    )
    show()
    const message = await screen.findByText(/wurde bereits mit anderen Aufnahmen zusammengeführt/)
    const tiles = screen.getAllByRole('listitem')
    expect(tiles).toHaveLength(4)
    expect(tiles.filter(tile => tile.contains(message))).toEqual([tiles[3]])
    expect(tiles[3]).toHaveTextContent('Recording d')
  })

  it('names the recording and the reason without a link for an unavailable activity', async () => {
    cases.mockResolvedValue(
      queueOf({
        ...queueEntry,
        blocked: true,
        blockers: [{ recording_id: 'activity-a', reason: 'multisport_leg', activity: null }],
      }),
    )
    show()
    const message = await screen.findByText(/gehört zu einer Multisport-Aktivität/)
    expect(message).toHaveTextContent('Morning Ride')
    expect(within(message).queryByRole('link')).toBeNull()
  })
  it('keeps blocked cases dismissible and draws separate legs without fetching streams', async () => {
    const blocked = decision(side(null, recording('a', { track_geojson: multi })), side(null, recording('b')))
    cases.mockResolvedValue(queueOf({ ...blocked, blocked: true }))
    show()
    await screen.findByText(i18n.t('recordingCards.blocked'))
    expect(button('dismiss')).toBeEnabled()
    expect(screen.queryByRole('button', { name: label('groupOnly') })).toBeNull()
    expect(screen.getByRole('img').querySelector('path')?.getAttribute('d')?.match(/M/g)).toHaveLength(2)
    expect(vi.mocked(apiClient).mock.calls).toHaveLength(2)
  })
})

describe('confirming two groups', () => {
  it('freezes the displayed snapshot and replaces both sides, tracks and comparisons only on conflict', async () => {
    post.mockRejectedValueOnce(conflict())
    const { client } = await openMerge()
    expect(dialog().getAllByRole('listitem')).toHaveLength(4)
    for (const id of ['a', 'b', 'c', 'd', 'e', 'f', 'g']) client.setQueryData(['activity', id], {})
    cases.mockResolvedValue(queueOf(fresh))
    await act(async () => {
      await client.invalidateQueries({ queryKey: ['fusion-queue'] })
    })
    expect(dialog().getByText('Recording c')).toBeInTheDocument()
    expect(dialog().queryByRole('img')).toBeNull()
    submit()
    await dialog().findByText(i18n.t('groupMerge.changed'))
    expect(post).toHaveBeenCalledExactlyOnceWith('/recording-groups/one/merge', {
      group_id: 'two',
      activity_ids: ['a', 'b', 'c', 'd'],
    })
    expect(dialog().getByText('Recording e')).toBeInTheDocument()
    expect(dialog().getByText('Recording f')).toBeInTheDocument()
    expect(dialog().queryByText('Recording c')).toBeNull()
    expect(dialog().getByRole('img')).toBeInTheDocument()
    expect(dialog().getByText(/92–98 %/)).toBeInTheDocument()
    expect(dialog().getByText(/1h 15m/)).toBeInTheDocument()
    expect(cases).toHaveBeenCalledTimes(3)
    cases.mockResolvedValue(queueOf())
    await waitFor(() => expect(confirm()).toBeEnabled())
    submit()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(post).toHaveBeenLastCalledWith('/recording-groups/one/merge', {
      group_id: 'two',
      activity_ids: ['a', 'b', 'e', 'f', 'g'],
    })
    for (const id of ['a', 'b', 'c', 'd', 'e', 'f', 'g'])
      expect(client.getQueryState(['activity', id])?.isInvalidated).toBe(true)
    expect(heading()).toHaveFocus()
    expect(addToast).toHaveBeenCalledWith(
      expect.objectContaining({ duration: 0, message: expect.stringContaining('Recording a') }),
    )
    act(() => addToast.mock.calls[0][0].action.onClick())
    expect(screen.getByText('/activities/group/one')).toBeInTheDocument()
  })
  it.each(['missing', 'blocked'] as const)('closes for a %s case with the right reason', async reason => {
    post.mockRejectedValueOnce(conflict())
    await openMerge()
    cases.mockResolvedValue(reason === 'blocked' ? queueOf({ ...merge, blocked: true }) : { ...queueOf(), total: 101 })
    submit()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(heading()).toHaveFocus()
    expect(addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        title: i18n.t(reason === 'blocked' ? 'recordingCards.blocked' : 'recordingCards.changed'),
      }),
    )
  })
  it('requires a new confirmation even after a failed reload and a retry returning the same IDs', async () => {
    post.mockRejectedValueOnce(conflict())
    await openMerge()
    cases.mockRejectedValueOnce(failure)
    submit()
    await dialog().findByText(i18n.t('groupMerge.loadFailed'))
    expect(confirm()).toBeDisabled()
    expect(dialog().queryByText('Recording a')).toBeNull()
    fireEvent.click(dialog().getByText(i18n.t('common.retry')))
    await dialog().findByText(i18n.t('groupMerge.changed'))
    expect(confirm()).toBeEnabled()
    expect(post).toHaveBeenCalledOnce()
  })
  it('does not confirm a group missing its primary and returns focus on cancel', async () => {
    cases.mockResolvedValue(queueOf(withoutPrimary))
    const { trigger } = await openMerge()
    expect(confirm()).toBeDisabled()
    expect(dialog().getByText(i18n.t('groupMerge.noPrimary'))).toBeInTheDocument()
    expect(dialog().queryByText(i18n.t('recordingCards.double'))).toBeNull()
    expect(dialog().getByText('Recording x')).toBeInTheDocument()
    expect(
      dialog()
        .getAllByRole('link')
        .map(a => a.getAttribute('href')),
    ).toContain('/activities/group/one')
    fireEvent.click(dialog().getByText(i18n.t('common.cancel')))
    expect(trigger).toHaveFocus()
  })
  it.each(['noPrimary', 'hidden'] as const)(
    'explains a changed case without requesting confirmation when blocked by %s',
    async reason => {
      post.mockRejectedValueOnce(conflict())
      await openMerge()
      cases.mockResolvedValue(queueOf(reason === 'hidden' ? fresh : withoutPrimary))
      submit()
      if (reason === 'hidden') {
        await dialog().findByText(i18n.t('groupMerge.changed'))
        await waitFor(() => expect(confirm()).toBeEnabled())
        post.mockRejectedValueOnce(conflict('primary_hidden'))
        submit()
      }
      await dialog().findByText(i18n.t(`groupMerge.${reason}`))
      expect(dialog().queryByText(i18n.t('groupMerge.changed'))).toBeNull()
      expect(dialog().getByText(i18n.t('recordingCards.changed'))).toBeInTheDocument()
      expect(confirm()).toBeDisabled()
    },
  )
  it('keeps a busy confirmation retryable and links to both groups for a hidden primary', async () => {
    post.mockRejectedValueOnce(conflict('fusion_busy')).mockRejectedValueOnce(conflict('primary_hidden'))
    await openMerge()
    cases.mockResolvedValue(queueOf(fresh))
    submit()
    await dialog().findByText(i18n.t('groupMerge.busy'))
    expect(confirm()).toBeEnabled()
    submit()
    await dialog().findByText(i18n.t('groupMerge.hidden'))
    expect(post.mock.calls[0]).toEqual(post.mock.calls[1])
    expect(confirm()).toBeDisabled()
    for (const id of ['one', 'two'])
      expect(
        dialog()
          .getAllByRole('link')
          .some(a => a.getAttribute('href') === '/activities/group/' + id),
      ).toBe(true)
  })
  it.each([new ApiError(404, '', { status: 404 }), conflict('multisport_leg'), failure])(
    'reports a rejected merge and refreshes the list',
    async error => {
      post.mockRejectedValueOnce(error)
      await openMerge()
      cases.mockResolvedValue(queueOf())
      submit()
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
      expect(heading()).toHaveFocus()
      expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error', duration: 0 }))
      expect(cases).toHaveBeenCalledTimes(2)
    },
  )
})

describe('independent sections', () => {
  it('shows the full count and explains that more cases follow', async () => {
    cases.mockResolvedValue({ ...queueOf(queueEntry), total: 132 })
    show()
    await screen.findByText('Morning Ride')
    expect(heading()).toHaveTextContent('132')
    expect(screen.getByText(i18n.t('recordingCards.remaining', { count: 1 }))).toBeInTheDocument()
  })
  it('shows loading alone while offline', () => {
    onlineManager.setOnline(false)
    try {
      show()
      expect(screen.getAllByText(i18n.t('common.loading'))).toHaveLength(2)
      expect(screen.queryByText(label('noGpsPairs'))).toBeNull()
    } finally {
      onlineManager.setOnline(true)
    }
  })
  it('leaves decisions usable after a group failure and never shows stale choices when their reload fails', async () => {
    overview.mockRejectedValueOnce(failure)
    cases.mockResolvedValueOnce(queueOf(queueEntry)).mockRejectedValueOnce(failure)
    show()
    await screen.findByText('Morning Ride')
    expect(button('groupOnly')).toBeEnabled()
    expect(screen.queryByText(i18n.t('workshopOperations.duplicateReview.empty'))).toBeNull()
    overview.mockResolvedValue({ total: 1, groups: [group('g', recording('member'))] })
    fireEvent.click(screen.getByText(i18n.t('workshopOperations.duplicateReview.refreshList')))
    await screen.findByText(i18n.t('workshopOperations.duplicateReview.viewGroup'))
    expect(screen.queryByText('Morning Ride')).toBeNull()
    expect(screen.queryByText(label('noGpsPairs'))).toBeNull()
    fireEvent.click(retry())
    await screen.findByText('Recording a')
  })
  it('refreshes the overview and the count after comparison without job notifications', async () => {
    cases.mockResolvedValueOnce({ ...queueOf(), computing: true })
    const client = show()
    client.setQueryData(['recording-groups-badge'], {})
    await screen.findByText(label('computing'))
    expect(screen.queryByText(label('noGpsPairs'))).toBeNull()
    await screen.findByText('Recording a', {}, { timeout: 5000 })
    await waitFor(() => expect(overview).toHaveBeenCalledTimes(2))
    expect(client.getQueryState(['recording-groups-badge'])?.isInvalidated).toBe(true)
  })
  it('retains the sport and the open question on a failed group refresh, but blocks a stale confirmation', async () => {
    const team = questionedGroup()
    overview.mockResolvedValue({ total: 1, groups: [team] })
    const client = show()
    const choice = await screen.findByRole('radio', { name: /Rennrad/ })
    fireEvent.click(choice)
    fireEvent.click(screen.getByText(i18n.t('workshopOperations.recordingGroup.dissolveGroup')))
    const confirmDissolve = () => dialog().getByText(i18n.t('workshopOperations.recordingGroup.confirmDissolveYes'))
    const refreshGroups = () => client.invalidateQueries({ queryKey: ['recording-groups'] })
    overview.mockRejectedValueOnce(failure)
    await act(refreshGroups)
    await waitFor(() => expect(confirmDissolve()).toBeDisabled())
    expect(choice).toBeChecked()
    await act(refreshGroups)
    await waitFor(() => expect(confirmDissolve()).toBeEnabled())
    expect(choice).toBeChecked()
    expect(post).not.toHaveBeenCalled()
  })
  it('reads the loaded pages again when groups change places under the same total', async () => {
    const order = ['g1', 'g2', 'g3', 'g4']
    overview.mockImplementation(async offset => ({
      total: 100,
      groups: order.slice(offset / 25, offset / 25 + 2).map(id => group(id, recording('of-' + id))),
    }))
    show()
    await screen.findAllByText('Recording of-g2')
    // The first group moves to the end, so g3 slips from page two to page one.
    order.push(order.shift()!)
    fireEvent.click(await screen.findByRole('button', { name: i18n.t('recordingCards.more') }))
    await screen.findAllByText('Recording of-g3')
    for (const id of order) await screen.findAllByText('Recording of-' + id)
    expect(overview.mock.calls.flat()).toEqual([0, 50, 0, 50])
  })

  it('reloads shifted pages, deduplicates and refreshes all loaded offsets after dissolving on page three', async () => {
    let total = 151
    const page = (offset: number) => ({ total, groups: [group('g' + offset, recording('a' + offset))] })
    overview.mockImplementation(async offset => page(offset))
    show()
    const more = () => screen.getByRole('button', { name: i18n.t('recordingCards.more') })
    const loadMore = async () => {
      await waitFor(() => expect(more()).toBeEnabled())
      fireEvent.click(more())
    }
    await screen.findByText('151')
    total = 150
    await loadMore()
    await screen.findByText('150')
    expect(overview.mock.calls.flat()).toEqual([0, 50, 0, 50])
    overview.mockResolvedValueOnce({ total, groups: [...page(50).groups, ...page(100).groups] })
    await loadMore()
    await waitFor(() =>
      expect(screen.getAllByText(i18n.t('workshopOperations.duplicateReview.viewGroup'))).toHaveLength(3),
    )
    expect(screen.queryByText(i18n.t('recordingCards.more'))).toBeNull()
    total = 149
    const dissolve = i18n.t('workshopOperations.recordingGroup.dissolveGroup')
    fireEvent.click(screen.getAllByText(dissolve)[2])
    fireEvent.click(screen.getByText(i18n.t('workshopOperations.recordingGroup.confirmDissolveYes')))
    await screen.findByText('149')
    expect(post).toHaveBeenCalledWith('/recording-groups/g100/dissolve', undefined)
    expect(overview.mock.calls.flat().slice(-3)).toEqual([0, 50, 100])
  })
})

describe('the exact pairs of a decision', () => {
  const answers = merge.pairs.map(({ activity_id_a, activity_id_b }) => ({ activity_id_a, activity_id_b }))
  const decisions = answers.map((pair, i) => ({ ...pair, dismissed_at: `2026-03-04T05:06:07.12345${i}Z` }))
  beforeEach(() => {
    post.mockImplementation(async (_, body) => {
      const pair = body as (typeof answers)[number]
      return decisions.find(p => p.activity_id_a === pair.activity_id_a && p.activity_id_b === pair.activity_id_b)
    })
  })
  it('dismisses and restores just the four comparisons, retrying only failed restores', async () => {
    cases.mockResolvedValueOnce(queueOf(merge)).mockResolvedValueOnce(queueOf())
    show()
    await screen.findByText('Recording a')
    fireEvent.click(button('dismiss'))
    await screen.findByText(label('noGpsPairs'))
    expect(heading()).toHaveFocus()
    expect(post.mock.calls).toEqual(answers.map(pair => ['/fusion-candidates/dismiss', pair]))
    post.mockClear().mockRejectedValueOnce(failure).mockRejectedValueOnce(conflict())
    act(() => addToast.mock.calls[0][0].action.onClick())
    await screen.findByText('Recording a')
    expect(post.mock.calls).toEqual(decisions.map(pair => ['/fusion-candidates/restore', pair]))
    const [changed, failed] = addToast.mock.calls.slice(1).map(([toast]) => toast)
    expect(changed).toMatchObject({ type: 'error', message: i18n.t('recordingCards.changed') })
    expect(changed.action).toBeUndefined()
    expect(failed).toMatchObject({ type: 'error', message: expect.stringContaining('1 von 4') })
    act(() => failed.action.onClick())
    await waitFor(() => expect(cases).toHaveBeenCalledTimes(4))
    expect(post.mock.calls.slice(4)).toEqual([['/fusion-candidates/restore', decisions[0]]])
    expect(overview).toHaveBeenCalledOnce()
  })
  it('reloads even after one dismissal fails, then saves only the remaining pair', async () => {
    cases
      .mockResolvedValueOnce(queueOf(merge))
      .mockResolvedValueOnce(queueOf({ ...merge, pairs: [merge.pairs[0]] }))
      .mockResolvedValue(queueOf())
    post.mockRejectedValueOnce(failure)
    show()
    await screen.findByText('Recording a')
    fireEvent.click(button('dismiss'))
    await screen.findByText(/Wert für 1 von 4 Paaren/)
    expect(addToast.mock.calls[0][0]).toMatchObject({ type: 'error', message: expect.stringContaining('1 von 4') })
    expect(post).toHaveBeenCalledTimes(4)
    // The next answer clears its group, and with it any undo in there.
    expect(addToast.mock.calls[0][0].group).toBeUndefined()
    fireEvent.click(button('dismiss'))
    await screen.findByText(label('noGpsPairs'))
    expect(post.mock.calls.slice(4)).toEqual([['/fusion-candidates/dismiss', answers[0]]])
    expect(overview).toHaveBeenCalledOnce()
  })
  it('uses the largest gap across sides only, with each start in its own time zone', async () => {
    const item = decision(
      side(null, recording('single', { started_at: '2026-05-31T08:30:00Z', timezone: 'Europe/Berlin' })),
      side('team', recording('first'), recording('last', { started_at: '2026-05-31T09:00:00Z' })),
    )
    cases.mockResolvedValue(queueOf(item))
    show()
    await screen.findByText(/30 min Zeitdifferenz/)
    expect(screen.getByText(/10:30/)).toBeInTheDocument()
    expect(screen.queryByRole('img')).toBeNull()
  })
  it.each([
    [1, /Eine Strecke liegt auf der anderen und deckt 1 % davon ab/],
    [0, /deckt unter 1 % davon ab/],
    [0.2, /deckt unter 1 % davon ab/],
    [49.4, /deckt 49 % davon ab/],
    [49.5, /50 % Überlappung/],
  ] as const)('explains a single comparison with %s percent coverage', async (value, expected) => {
    const item = decision(side(null, recording('a')), side(null, recording('b')))
    item.pairs[0].overlap_percent = value
    cases.mockResolvedValue(queueOf(item))
    show()
    await screen.findByText(expected)
  })
  it.each([
    [2.8, 3.2, /deckt 3 % davon ab/],
    [0, 0, /deckt unter 1 % davon ab/],
    [0, 20, /deckt unter 1 % bis 20 % davon ab/],
    [0.2, 20, /deckt unter 1 % bis 20 % davon ab/],
    [3, 49, /deckt 3–49 % davon ab/],
    [3, 50, /3–50 % Überlappung/],
  ] as const)('keeps the pair count for group coverage from %s to %s', async (min_percent, max_percent, expected) => {
    cases.mockResolvedValue(queueOf())
    const g = group('g', recording('a'), recording('b'), recording('c'))
    g.overlap = { min_percent, max_percent, compared_pairs: 2, possible_pairs: 3 }
    overview.mockResolvedValue({ total: 1, groups: [g] })
    show()
    expect(await screen.findByText(expected)).toHaveTextContent('Wert für 2 von 3 Paaren')
  })
  it('shows partial group coverage, fused results and missing values independently of tracks', async () => {
    cases.mockResolvedValue(queueOf())
    const g = group(
      'g',
      recording('first', { is_primary: true, is_fused: true }),
      recording('second', { track_geojson: multi }),
      recording('third'),
    )
    overview.mockResolvedValue({
      total: 1,
      groups: [{ ...g, overlap: { min_percent: 91.8, max_percent: 99.6, compared_pairs: 2, possible_pairs: 3 } }],
    })
    show()
    await screen.findByText(/92–100 % Überlappung/)
    expect(screen.getByText(/Wert für 2 von 3 Paaren/)).toBeInTheDocument()
    expect(screen.getByText(/unter 1 min/)).toBeInTheDocument()
    const primary = within(screen.getAllByRole('listitem')[0])
    expect(primary.getByText('Primär')).toBeInTheDocument()
    expect(primary.getByText('Fusioniert')).toBeInTheDocument()
    expect(primary.getByText('—')).toBeInTheDocument()
    expect(screen.getByRole('img').querySelectorAll('path')).toHaveLength(1)
  })
})
