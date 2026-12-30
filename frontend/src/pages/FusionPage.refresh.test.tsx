import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import '@testing-library/jest-dom/vitest'
import { fetchActivityStreams } from '@/api/activities'
import { ApiError } from '@/api/client'
import { executeFusionMerge } from '@/api/fusion'
import { fetchRecordingGroupMembers } from '@/api/recordingGroups'
import { i18n } from '@/i18n/i18n'
import type { RecordingGroupMember, StreamPoint } from '@/api/types'
import { recordingMember } from '@/test/recordingGroup'
import FusionPage from './FusionPage'

const navigate = vi.fn()
vi.mock('react-router-dom', async importOriginal => ({
  ...(await importOriginal<typeof import('react-router-dom')>()),
  useNavigate: () => navigate,
}))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/components/comparison/MultiTrackMap', () => ({ default: () => null }))
vi.mock('@/components/comparison/StreamChartContainer', () => ({ default: () => null }))
vi.mock('@/api/activities', () => ({ fetchActivityStreams: vi.fn(async () => []) }))
vi.mock('@/api/fusion', () => ({ executeFusionMerge: vi.fn() }))
vi.mock('@/api/recordingGroups', () => ({
  fetchRecordingGroup: vi.fn(async () => ({ id: 'g', members: [] })),
  fetchRecordingGroupMembers: vi.fn(),
}))

const member = (id: string, changes: Partial<RecordingGroupMember> = {}): RecordingGroupMember => ({
  ...recordingMember(1),
  activity_id: id,
  ...changes,
})
const used = (id: string) => member(id, { fusion_source_count: 1 })

let client: QueryClient

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(fetchActivityStreams).mockImplementation(async () => [])
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})

function renderPage() {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/fusion?group=g']}>
        <FusionPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

/** Opens the page and waits for the preselection, which follows the data. */
async function open(...members: RecordingGroupMember[]) {
  vi.mocked(fetchRecordingGroupMembers).mockResolvedValue(members)
  const page = renderPage()
  await waitFor(() => expect(screen.getByRole('button', { name: mergeLabel() })).toBeEnabled())
  return page
}

/** The group is loaded again while the page is open. */
async function refresh(...members: RecordingGroupMember[]) {
  vi.mocked(fetchRecordingGroupMembers).mockResolvedValue(members)
  await act(async () => {
    await client.invalidateQueries({ queryKey: ['recording-group-members', 'g'] })
    // The query client tells its observers in the next task.
    await new Promise(resolve => setTimeout(resolve, 0))
  })
}

const mergeLabel = () => i18n.t('workshopOperations.fusion.merge')
const radio = (field: string, value: string) =>
  document.querySelector<HTMLInputElement>(`input[name="field-${field}"][value="${value}"]`)!
const sourceSelects = () => screen.getAllByRole<HTMLSelectElement>('combobox').filter(s => !s.closest('label'))
const sources = () => sourceSelects().map(s => s.value)
const gpsPrimary = () =>
  screen.getByRole<HTMLSelectElement>('combobox', {
    name: new RegExp(i18n.t('workshopOperations.fusion.primaryGpsSource')),
  })
const removeButtons = () => screen.getAllByTitle(i18n.t('workshopOperations.fusion.removeSourceTitle'))

async function merge() {
  vi.mocked(executeFusionMerge).mockReturnValue(new Promise(() => {}))
  fireEvent.click(screen.getByRole('button', { name: mergeLabel() }))
  await waitFor(() => expect(executeFusionMerge).toHaveBeenCalledOnce())
  return vi.mocked(executeFusionMerge).mock.calls[0]![0]
}

describe('a refresh while the fusion is being set up', () => {
  it('keeps the choices and offers a recording that joined without selecting it', async () => {
    await open(member('a'), member('b'))
    fireEvent.click(radio('__meta_title__', 'b'))
    fireEvent.click(radio('gps', 'fuse'))

    await refresh(member('a'), member('b'), member('joined'))

    expect(sources()).toEqual(['a', 'b'])
    expect(radio('__meta_title__', 'b')).toBeChecked()
    expect(radio('gps', 'fuse')).toBeChecked()
    expect(
      screen.getByRole('button', { name: new RegExp(i18n.t('workshopOperations.fusion.addSource')) }),
    ).toBeEnabled()
    expect([...sourceSelects()[0]!.options].map(o => o.value)).toContain('joined')
    expect(fetchActivityStreams).not.toHaveBeenCalledWith('joined', expect.anything())
  })

  it('removes only what names a recording that can no longer be fused', async () => {
    await open(member('a'), member('b'), member('c'), member('d'))
    fireEvent.click(radio('gps', 'fuse'))
    fireEvent.change(gpsPrimary(), { target: { value: 'b' } })
    fireEvent.click(radio('__meta_title__', 'c'))
    fireEvent.click(radio('__meta_tags__', 'a'))

    await refresh(member('a'), used('b'), member('c'), member('d'))

    expect(sources()).toEqual(['a', 'c', 'd'])
    expect(radio('gps', 'fuse')).toBeChecked()
    expect(gpsPrimary().value).toBe('a')
    expect(radio('__meta_title__', 'c')).toBeChecked()
    expect(radio('__meta_tags__', 'a')).toBeChecked()

    // The one with the chosen title has left the group.
    await refresh(member('a'), used('b'), member('d'))

    expect(sources()).toEqual(['a', 'd'])
    expect(radio('__meta_tags__', 'a')).toBeChecked()
    const request = await merge()
    expect(request.sources).toEqual(['a', 'd'])
    expect(request.title_source).toBeUndefined()
    expect(request.tags_source).toBe('a')
    expect(request.field_map.gps).toBe('fuse')
    expect(request.gps_fusion_config?.primary_source).toBe('a')
  })
})

describe('the preferred GPS source', () => {
  it.each([
    ['removing it', () => fireEvent.click(removeButtons()[1]!)],
    [
      'choosing another recording in its place',
      () => {
        fireEvent.click(removeButtons()[2]!)
        fireEvent.change(sourceSelects()[1]!, { target: { value: 'c' } })
      },
    ],
  ])('does not stay after %s', async (_, change) => {
    await open(member('a'), member('b'), member('c'))
    fireEvent.click(radio('gps', 'fuse'))
    fireEvent.change(gpsPrimary(), { target: { value: 'b' } })

    change()
    fireEvent.click(radio('gps', 'fuse'))

    expect(gpsPrimary().value).toBe('a')
    const request = await merge()
    expect(request.gps_fusion_config?.primary_source).toBe('a')
    expect(request.sources).not.toContain('b')
  })
})

/** One stream point per recording with the given data. */
function withData(data: Record<string, Partial<StreamPoint>>) {
  vi.mocked(fetchActivityStreams).mockImplementation(async id => [
    { time: '2026-05-18T08:00:00Z', ...data[id] } as StreamPoint,
  ])
}

/** Selects a field once the data of its source has loaded. */
async function choose(field: string, source: string) {
  await waitFor(() => expect(radio(field, source)).toBeEnabled())
  fireEvent.click(radio(field, source))
}

describe('the preselected fields', () => {
  it('come from the richest source once the data of all sources has loaded', async () => {
    let arrive = () => {}
    const late = new Promise<void>(resolve => {
      arrive = resolve
    })
    vi.mocked(fetchActivityStreams).mockImplementation(async id => {
      if (id === 'b') await late
      const data = id === 'b' ? { heart_rate: 130, power_w: 200 } : { heart_rate: 120 }
      return [{ time: '2026-05-18T08:00:00Z', ...data } as StreamPoint]
    })
    vi.mocked(fetchRecordingGroupMembers).mockResolvedValue([member('a'), member('b')])
    renderPage()
    await waitFor(() => expect(radio('hr', 'a')).toBeEnabled())
    expect(radio('gps', 'a')).not.toBeChecked()

    await act(async () => arrive())

    await waitFor(() => expect(radio('hr', 'b')).toBeChecked())
    expect(radio('power', 'b')).toBeChecked()
    expect(radio('gps', 'b')).toBeChecked()
  })

  it('are chosen from the others when the data of one source cannot be loaded', async () => {
    vi.mocked(fetchActivityStreams).mockImplementation(async id => {
      if (id === 'b') throw new Error('unavailable')
      return [{ time: '2026-05-18T08:00:00Z', heart_rate: 120 } as StreamPoint]
    })
    await open(member('a'), member('b'))
    await waitFor(() => expect(radio('hr', 'a')).toBeChecked())
  })
})

describe('data fields of a recording that drops out', () => {
  it('replaces its chosen fields once the remaining streams arrive', async () => {
    let arrive = () => {}
    const late = new Promise<void>(resolve => {
      arrive = resolve
    })
    vi.mocked(fetchActivityStreams).mockImplementation(async id => {
      if (id === 'c') await late
      const data = id === 'a' ? { heart_rate: 120 } : id === 'c' ? { heart_rate: 130, altitude_m: 100 } : {}
      return [{ time: '2026-05-18T08:00:00Z', ...data } as StreamPoint]
    })
    vi.mocked(fetchRecordingGroupMembers).mockResolvedValue([member('a'), member('b'), member('c')])
    renderPage()
    await choose('hr', 'a')
    await choose('gps', 'b')

    await refresh(member('b'), member('c'))
    expect(sources()).toEqual(['b', 'c'])
    expect(radio('hr', 'c')).toBeDisabled()
    expect(screen.getByRole('button', { name: mergeLabel() })).toBeDisabled()

    await act(async () => arrive())

    await waitFor(() => expect(radio('hr', 'c')).toBeChecked())
    expect(radio('altitude', 'c')).not.toBeChecked()
    expect((await merge()).field_map).toEqual({ gps: 'b', hr: 'c' })
  })

  it('still replaces a missing field after another recording is added', async () => {
    let arrive = () => {}
    const late = new Promise<void>(resolve => {
      arrive = resolve
    })
    vi.mocked(fetchActivityStreams).mockImplementation(async id => {
      if (id === 'c') await late
      const data = id === 'a' || id === 'c' ? { heart_rate: 130 } : {}
      return [{ time: '2026-05-18T08:00:00Z', ...data } as StreamPoint]
    })
    vi.mocked(fetchRecordingGroupMembers).mockResolvedValue([member('a'), member('b'), member('c'), member('d')])
    renderPage()
    await waitFor(() => expect(removeButtons()).toHaveLength(4))
    fireEvent.click(removeButtons()[3]!)
    await choose('hr', 'a')
    await choose('gps', 'b')
    await refresh(member('b'), member('c'), member('d'))

    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('workshopOperations.fusion.addSource')) }))

    expect(sources()).toEqual(['b', 'c', 'd'])
    expect(screen.getByRole('button', { name: mergeLabel() })).toBeDisabled()
    await act(async () => arrive())
    await waitFor(() => expect(radio('hr', 'c')).toBeChecked())
    expect((await merge()).field_map).toEqual({ gps: 'b', hr: 'c' })
  })

  it('keeps a replacement chosen by hand while another source is still loading', async () => {
    const arrivals: Record<string, () => void> = {}
    const late: Partial<Record<string, Promise<void>>> = Object.fromEntries(
      ['c', 'd'].map(id => [
        id,
        new Promise<void>(resolve => {
          arrivals[id] = resolve
        }),
      ]),
    )
    vi.mocked(fetchActivityStreams).mockImplementation(async id => {
      if (late[id]) await late[id]
      const data = id === 'b' ? {} : { heart_rate: 130, ...(id === 'c' ? { altitude_m: 100 } : {}) }
      return [{ time: '2026-05-18T08:00:00Z', ...data } as StreamPoint]
    })
    vi.mocked(fetchRecordingGroupMembers).mockResolvedValue([member('a'), member('b'), member('c'), member('d')])
    renderPage()
    await choose('hr', 'a')
    await choose('gps', 'b')
    await refresh(member('b'), member('c'), member('d'))

    await act(async () => arrivals.d!())
    await choose('hr', 'd')
    await act(async () => arrivals.c!())

    await waitFor(() => expect(radio('hr', 'c')).toBeEnabled())
    expect(radio('hr', 'd')).toBeChecked()
    expect((await merge()).field_map).toEqual({ gps: 'b', hr: 'd' })
  })

  it('come from the sources that stay, and the other choices stay', async () => {
    withData({
      a: { heart_rate: 120 },
      b: { heart_rate: 130, power_w: 200 },
      // Has the most kinds of data, but no heart rate.
      c: { altitude_m: 100, cadence: 80 },
    })
    await open(member('a'), member('b'), member('c'))
    await choose('gps', 'b')
    await choose('hr', 'b')
    await choose('power', 'b')
    await choose('cadence', 'c')

    await refresh(member('a'), used('b'), member('c'))

    expect(radio('hr', 'a')).toBeChecked()
    const request = await merge()
    expect(request.sources).toEqual(['a', 'c'])
    expect(request.field_map).toEqual({ gps: 'c', hr: 'a', cadence: 'c' })
  })

  it('leave no other field preselected when none of them is left', async () => {
    // The richest one is preselected for all it has.
    withData({ a: { heart_rate: 120 }, b: { power_w: 200, altitude_m: 100 }, c: { heart_rate: 125 } })
    const without = (id: string, changes = {}) => member(id, { has_gps: false, ...changes })
    await open(without('a'), without('b'), without('c'))
    expect(radio('power', 'b')).toBeChecked()

    await refresh(without('a'), without('b', { fusion_source_count: 1 }), without('c'))

    expect(sources()).toEqual(['a', 'c'])
    expect(radio('hr', 'a')).not.toBeChecked()
    expect(radio('hr', 'c')).not.toBeChecked()
    expect(screen.getByRole('button', { name: mergeLabel() })).toBeDisabled()
  })
})

it('says that two sources are needed until a second one is selected again', async () => {
  await open(member('a'), member('b'))
  const hint = i18n.t('workshopOperations.fusion.selectTwoSources')
  expect(screen.queryByText(hint)).not.toBeInTheDocument()
  vi.mocked(fetchRecordingGroupMembers).mockResolvedValue([member('a'), used('b'), member('joined')])

  await act(async () => {
    await client.invalidateQueries({ queryKey: ['recording-group-members', 'g'] })
    await new Promise(resolve => setTimeout(resolve, 0))
  })

  expect(sources()).toEqual(['a'])
  expect(screen.getByRole('status')).toHaveTextContent(hint)

  fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('workshopOperations.fusion.addSource')) }))

  expect(sources()).toEqual(['a', 'joined'])
  expect(screen.queryByText(hint)).not.toBeInTheDocument()
})

it.each([
  ['shows the hint instead of the old recordings when the group is gone', 404, true],
  ['keeps the editor when loading them again fails otherwise', 500, false],
])('%s', async (_, status, gone) => {
  await open(member('a'), member('b'))
  vi.mocked(fetchRecordingGroupMembers).mockRejectedValue(new ApiError(status, 'failed'))

  await act(async () => {
    await client.invalidateQueries({ queryKey: ['recording-group-members', 'g'] })
    await new Promise(resolve => setTimeout(resolve, 0))
  })

  if (!gone) return expect(screen.getByRole('button', { name: mergeLabel() })).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: mergeLabel() })).not.toBeInTheDocument()
  expect(screen.getByRole('status')).toHaveTextContent(i18n.t('workshopOperations.recordingGroup.loadFailed'))
  expect(
    screen.getByRole('link', { name: i18n.t('workshopOperations.recordingGroup.backToActivities') }),
  ).toHaveAttribute('href', '/activities')
  expect(
    screen.queryByRole('link', { name: i18n.t('workshopOperations.fusion.backToGroup', { group: '' }) }),
  ).not.toBeInTheDocument()
})

const refusal = (code: string) => new ApiError(409, code, { code })

describe('a running or refused fusion', () => {
  it('keeps the editor while it runs and shows the new state once it fails', async () => {
    await open(member('a'), member('b'), member('result'))
    let fail: (error: Error) => void = () => {}
    vi.mocked(executeFusionMerge).mockReturnValue(
      new Promise((_, reject) => {
        fail = reject
      }),
    )
    fireEvent.click(screen.getByRole('button', { name: mergeLabel() }))

    await refresh(used('a'), used('b'), member('result'))

    expect(screen.getByRole('button', { name: i18n.t('workshopOperations.fusion.merging') })).toBeDisabled()
    expect(sources()).toEqual(['a', 'b', 'result'])
    expect(screen.queryByText(i18n.t('workshopOperations.fusion.tooFewSources'))).not.toBeInTheDocument()

    vi.spyOn(console, 'error').mockImplementation(() => {})
    await act(async () => fail(refusal('fusion_already_merged')))

    expect(await screen.findByRole('status')).toHaveTextContent(i18n.t('workshopOperations.fusion.tooFewSources'))
  })

  it('stays locked after it succeeded, while the activity page is still loading', async () => {
    await open(member('a'), member('b'))
    vi.mocked(executeFusionMerge).mockImplementation(async () => {
      vi.mocked(fetchRecordingGroupMembers).mockResolvedValue([used('a'), used('b'), member('result')])
      return { id: 'result' } as Awaited<ReturnType<typeof executeFusionMerge>>
    })

    await act(async () => fireEvent.click(screen.getByRole('button', { name: mergeLabel() })))

    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/activities/result'))
    await waitFor(() => expect(fetchRecordingGroupMembers).toHaveBeenCalledTimes(2))
    expect(screen.getByRole('button', { name: i18n.t('workshopOperations.fusion.merging') })).toBeDisabled()
    expect(sources()).toEqual(['a', 'b'])
  })

  it.each([
    ['fusion_already_merged', 2],
    ['fusion_source_missing', 2],
    ['fusion_source_not_member', 2],
    ['fusion_busy', 1],
  ])('loads the recordings again after %s only if they are outdated', async (code, loads) => {
    await open(member('a'), member('b'))
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.mocked(executeFusionMerge).mockRejectedValue(refusal(code))

    await act(async () => fireEvent.click(screen.getByRole('button', { name: mergeLabel() })))

    await waitFor(() => expect(screen.getByRole('button', { name: mergeLabel() })).toBeEnabled())
    expect(fetchRecordingGroupMembers).toHaveBeenCalledTimes(loads)
  })
})

it('offers to try again and the way to the group when the recordings do not load', async () => {
  vi.mocked(fetchRecordingGroupMembers).mockRejectedValueOnce(new Error('offline'))
  vi.mocked(fetchRecordingGroupMembers).mockResolvedValue([member('a'), member('b')])
  renderPage()
  expect(screen.getByRole('status')).toHaveTextContent(i18n.t('workshopOperations.fusion.loadingActivities'))
  await waitFor(() =>
    expect(screen.getByRole('status')).toHaveTextContent(i18n.t('workshopOperations.recordingGroup.loadFailed')),
  )
  expect(
    screen.getByRole('link', { name: i18n.t('workshopOperations.fusion.backToGroup', { group: '' }) }),
  ).toHaveAttribute('href', '/activities/group/g')

  fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))

  expect(await screen.findByRole('button', { name: mergeLabel() })).toBeInTheDocument()
})
