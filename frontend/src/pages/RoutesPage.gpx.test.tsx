import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { GpxFileBoundary } from '@/components/GpxFileBoundary'
import { i18n } from '@/i18n/i18n'
import { clearGpxHandoff, peekGpxPlannerHandoff, stageGpxReturnSelection } from '@/lib/gpx/handoff'
import { changeChoice, initialSelection } from '@/lib/gpx/selection'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import { UserProvider } from '@/providers/UserProvider'
import { ApiError } from '@/api/client'
import { makeFakeRoute } from '@/test-utils/routeFixtures'
import { createGpxRoute, listRoutes, type Capabilities } from '@/api/routes'
import { localGpxReader, mixed, previewFile } from '@/test/gpxPreview'
import RoutesPage from './RoutesPage'

vi.mock('@/hooks/useECharts', () => ({ useECharts: () => ({ current: null }) }))

vi.mock('@/api/routes', async original => ({
  ...(await original<typeof import('@/api/routes')>()),
  listRoutes: vi.fn(),
  createGpxRoute: vi.fn(),
}))

afterEach(() => {
  cleanup()
  clearGpxHandoff()
  vi.unstubAllGlobals()
  vi.resetAllMocks()
})

let lastMapLocation: { pathname: string; search: string; state: unknown } | null = null
function MapDestination() {
  const loc = useLocation()
  lastMapLocation = { pathname: loc.pathname, search: loc.search, state: loc.state }
  return <div data-testid="map-destination">map</div>
}

function mount(capabilities: Capabilities = { routing: true }) {
  lastMapLocation = null
  localGpxReader()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(['me'], { user_id: 'example', locale: 'en', units: 'metric' })
  client.setQueryData(['capabilities'], capabilities)
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/routes']}>
        <ToastProvider>
          <ModalProvider>
            <UserProvider>
              <GpxFileBoundary
                onUnavailable={() => {
                  throw new Error('Missing local receiver')
                }}
              >
                <Routes>
                  <Route path="/routes" element={<RoutesPage />} />
                  <Route path="/map" element={<MapDestination />} />
                </Routes>
              </GpxFileBoundary>
            </UserProvider>
          </ModalProvider>
        </ToastProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}

it('opens a local file on an empty list, keeps its filters and accepts replacement in the same dialog', async () => {
  vi.mocked(listRoutes).mockResolvedValue({ routes: [], total: 0, offset: 0, limit: 50 })
  const client = mount()
  const filter = await screen.findByPlaceholderText(i18n.t('routesPage.filters.searchPlaceholder'))
  fireEvent.change(filter, { target: { value: 'query' } })
  const trigger = screen.getByRole('button', { name: i18n.t('gpx.import') })
  trigger.focus()
  const input = document.querySelector<HTMLInputElement>('input[type=file]')!
  const pick = vi.spyOn(input, 'click')
  fireEvent.click(trigger)
  expect(pick).toHaveBeenCalledOnce()
  fireEvent.change(input, { target: { files: [mixed] } })
  const dialog = await screen.findByRole('dialog', { name: i18n.t('gpx.title') })
  await waitFor(() => expect(dialog.contains(document.activeElement)).toBe(true))
  expect(dialog.querySelectorAll('polyline')).toHaveLength(3)
  expect(dialog.querySelector('circle title')?.textContent).toBe('<Stop>')
  expect(dialog.textContent).toContain(i18n.t('gpx.notice.latitude'))
  fireEvent.click(
    within(dialog).getByRole('button', { name: i18n.t('gpx.visible', { label: i18n.t('gpx.course', { number: 2 }) }) }),
  )
  expect(dialog.querySelectorAll('polyline')).toHaveLength(2)
  fireEvent.drop(dialog, { dataTransfer: { types: ['Files'], files: [previewFile('')] } })
  await within(dialog).findByRole('alert')
  expect(dialog.querySelectorAll('polyline')).toHaveLength(2)
  fireEvent.drop(dialog, {
    dataTransfer: { types: ['Files'], files: [previewFile('<wpt lat="0" lon="1"><name>Second</name></wpt>')] },
  })
  await within(dialog).findByText('Second', { selector: 'bdi' })
  expect(dialog.querySelectorAll('polyline')).toHaveLength(0)
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(document.activeElement).toBe(trigger)
  expect(await screen.findByDisplayValue('query')).toBeTruthy()
  expect(
    JSON.stringify(
      client
        .getQueryCache()
        .getAll()
        .map(q => q.state.data),
    ),
  ).not.toContain('Test ridge')
})

it('keeps the local drop target even if the route list fails', async () => {
  vi.mocked(listRoutes).mockRejectedValue(new Error('offline'))
  mount()
  const failed = await screen.findByText(i18n.t('routesPage.loadError'))
  fireEvent.drop(failed, { dataTransfer: { types: ['Files'], files: [mixed] } })
  await screen.findByRole('dialog', { name: i18n.t('gpx.title') })
  expect(screen.getByText(i18n.t('gpx.found', { count: 3 }))).toBeTruthy()
})

const accepted = { status: 201 as const, route: { ...makeFakeRoute({ name: 'Saved course' }), version: 1 } }

async function openSelection(file: File, capabilities?: Capabilities) {
  vi.mocked(listRoutes).mockResolvedValue({ routes: [], total: 0, offset: 0, limit: 50 })
  mount(capabilities)
  const trigger = await screen.findByRole('button', { name: i18n.t('gpx.import') })
  fireEvent.drop(trigger, { dataTransfer: { types: ['Files'], files: [file] } })
  return within(await screen.findByRole('dialog', { name: i18n.t('gpx.title') }))
}

it('confirms separate routes in selection order, handles a duplicate and only copies on request', async () => {
  const send = vi
    .mocked(createGpxRoute)
    .mockResolvedValueOnce(accepted)
    .mockRejectedValueOnce(new ApiError(409, '', { code: 'duplicate' }))
    .mockResolvedValueOnce(accepted)
  const preview = await openSelection(mixed)
  const checks = preview.getAllByRole('checkbox') as HTMLInputElement[]
  fireEvent.click(checks[2])
  fireEvent.click(checks[0])
  fireEvent.click(
    preview.getByRole('button', { name: i18n.t('gpx.visible', { label: i18n.t('gpx.course', { number: 1 }) }) }),
  )
  fireEvent.click(preview.getByRole('button', { name: i18n.t('gpx.save.review') }))
  const review = within(screen.getByRole('dialog', { name: i18n.t('gpx.save.review') }))
  const save = review.getByRole('button', { name: i18n.t('gpx.save.confirm', { count: 2 }) }) as HTMLButtonElement
  expect(save.disabled).toBe(true)
  fireEvent.change(review.getByLabelText(i18n.t('gpx.save.shared')), { target: { value: 'hiking:' } })
  const name = review.getByRole('textbox')
  fireEvent.change(name, { target: { value: 'a'.repeat(201) } })
  expect(save.disabled).toBe(true)
  fireEvent.change(name, { target: { value: '  Loop  ' } })
  expect(save.disabled).toBe(false)
  expect(send).not.toHaveBeenCalled()
  fireEvent.click(save)
  const copy = await review.findByRole('button', { name: i18n.t('gpx.save.copy') })
  expect(send.mock.calls.map(([r]) => r.route.name)).toEqual(['Loop', 'Test ridge (1)'])
  expect(send.mock.calls.every(([r]) => r.route.sport_type === 'hiking' && !r.tag_ids && !r.allow_copy)).toBe(true)
  expect(checks.map(c => c.checked)).toEqual([true, false, false])
  expect(vi.mocked(listRoutes).mock.calls.filter(([params]) => params?.sort === 'created_at')).toHaveLength(2)
  fireEvent.click(copy)
  await waitFor(() => expect(review.getAllByText(i18n.t('gpx.save.saved'))).toHaveLength(2))
  expect(send).toHaveBeenCalledTimes(3)
  const [duplicate, confirmed] = send.mock.calls.slice(1).map(([req]) => req)
  expect(confirmed.allow_copy).toBe(true)
  expect(confirmed.route).toEqual(duplicate.route)
  expect(confirmed.operation_id).not.toBe(duplicate.operation_id)
})

it('retains the confirmed payload through dismissal and a lost response, even after the route has changed', async () => {
  const send = vi
    .mocked(createGpxRoute)
    .mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce({ status: 200, route: { ...makeFakeRoute(), version: 2 } })
  const preview = await openSelection(
    previewFile('<rte><type>hiking</type><rtept lat="0" lon="1"/><rtept lat="0" lon="2"/></rte>'),
  )
  const review = () => within(screen.getByRole('dialog', { name: i18n.t('gpx.save.review') }))
  const open = preview.getByRole('button', { name: i18n.t('gpx.save.review') })
  fireEvent.click(open)
  fireEvent.change(review().getByRole('textbox'), { target: { value: 'Local draft' } })
  fireEvent.click(review().getByRole('button', { name: i18n.t('gpx.save.confirm', { count: 1 }) }))
  fireEvent.keyDown(await review().findByText(i18n.t('gpx.save.uncertain')), { key: 'Escape' })
  expect(screen.getAllByRole('dialog')).toHaveLength(1)
  fireEvent.click(open)
  expect(review().getByText('Local draft')).toBeTruthy()
  fireEvent.click(review().getByRole('button', { name: i18n.t('common.retry') }))
  await review().findByText(i18n.t('gpx.save.changed'))
  expect(send).toHaveBeenCalledTimes(2)
  expect(send.mock.calls[0][0]).toEqual(send.mock.calls[1][0])
  expect((preview.getByRole('checkbox') as HTMLInputElement).checked).toBe(false)
})

it('rechecks changes from the planner dialog and blocks handoff until a lost copy is resolved', async () => {
  const send = vi
    .mocked(createGpxRoute)
    .mockRejectedValueOnce(new ApiError(409, '', { code: 'duplicate' }))
    .mockRejectedValueOnce(new ApiError(409, '', { code: 'duplicate' }))
    .mockRejectedValueOnce(new TypeError())
    .mockResolvedValueOnce({ ...accepted, status: 200 })
  const preview = await openSelection(mixed)
  const checks = preview.getAllByRole('checkbox')
  fireEvent.click(checks[0])
  const open = preview.getByRole('button', { name: i18n.t('gpx.save.review') })
  const edit = preview.getByRole('button', { name: i18n.t('gpx.edit.action') }) as HTMLButtonElement
  const review = () => within(screen.getByRole('dialog', { name: i18n.t('gpx.save.review') }))
  const confirm = () => review().getByRole('button', { name: i18n.t('gpx.save.confirm', { count: 1 }) })
  const copy = { name: i18n.t('gpx.save.copy') }
  const back = { name: i18n.t('common.back') }
  fireEvent.click(open)
  fireEvent.change(review().getByRole('combobox'), { target: { value: 'hiking:' } })
  fireEvent.change(review().getByRole('textbox'), { target: { value: 'First' } })
  fireEvent.click(confirm())
  await review().findByRole('button', copy)
  fireEvent.click(review().getByRole('button', back))
  fireEvent.click(edit)
  const planner = within(screen.getByRole('dialog', { name: i18n.t('gpx.edit.title') }))
  fireEvent.change(planner.getByRole('textbox'), { target: { value: 'Second' } })
  fireEvent.click(planner.getByRole('button', back))
  fireEvent.click(open)
  expect(review().queryByRole('button', copy)).toBeNull()
  fireEvent.click(confirm())
  fireEvent.click(await review().findByRole('button', copy))
  await review().findByText(i18n.t('gpx.save.uncertain'))
  fireEvent.click(review().getByRole('button', back))
  expect(edit.disabled).toBe(true)
  fireEvent.click(checks[0])
  fireEvent.click(checks[1])
  expect(edit.disabled).toBe(true)
  fireEvent.click(edit)
  expect(peekGpxPlannerHandoff('example')).toBeNull()
  fireEvent.click(checks[1])
  fireEvent.click(checks[0])
  fireEvent.click(open)
  expect(review().getByText('Second')).toBeTruthy()
  fireEvent.click(review().getByRole('button', { name: i18n.t('common.retry') }))
  await review().findByText(i18n.t('gpx.save.saved'))
  expect(send.mock.calls.map(([r]) => [r.route.name, r.allow_copy])).toEqual([
    ['First', false],
    ['Second', false],
    ['Second', true],
    ['Second', true],
  ])
  expect(send.mock.calls[3][0]).toEqual(send.mock.calls[2][0])
  fireEvent.click(review().getByRole('button', back))
  fireEvent.click(checks[1])
  expect(edit.disabled).toBe(false)
})

it('requires a new duplicate check after editing a rejected route and never posts free waypoints', async () => {
  const send = vi
    .mocked(createGpxRoute)
    .mockRejectedValueOnce(new ApiError(409, '', { code: 'duplicate' }))
    .mockResolvedValueOnce(accepted)
  const preview = await openSelection(
    previewFile(`
    <wpt lat="5" lon="4"><name>Spring</name></wpt>
    <trk><type>hiking</type><trkseg>
      <trkpt lat="1" lon="2"><ele>0</ele><time>2001-01-01T10:00:00Z</time></trkpt>
      <trkpt lat="2" lon="1"/>
    </trkseg></trk>`),
  )
  fireEvent.click(preview.getByRole('button', { name: i18n.t('gpx.save.review') }))
  const review = within(screen.getByRole('dialog', { name: i18n.t('gpx.save.review') }))
  const confirm = () => review.getByRole('button', { name: i18n.t('gpx.save.confirm', { count: 1 }) })
  fireEvent.click(confirm())
  const copy = await review.findByRole('button', { name: i18n.t('gpx.save.copy') })
  fireEvent.change(review.getByRole('textbox'), { target: { value: 'Revision' } })
  expect(copy.isConnected).toBe(false)
  fireEvent.click(confirm())
  await review.findByText(i18n.t('gpx.save.saved'))
  const [first, second] = send.mock.calls.map(([r]) => r)
  expect(second.operation_id).not.toBe(first.operation_id)
  expect(second.allow_copy).toBe(false)
  expect(second.route.name).toBe('Revision')
  expect(second.route.waypoints).toHaveLength(2)
  expect(second.route.elevation_profile?.map(p => p.ele_m)).toEqual([0, null])
  expect(JSON.stringify(second)).not.toMatch(/Spring|2001-01-01|example-preview/)
})

it('requires a single course for Edit in Planner, validates metadata, stages ephemeral handoff without history state, and works on already-saved courses', async () => {
  const send = vi.mocked(createGpxRoute).mockResolvedValueOnce(accepted)
  const preview = await openSelection(mixed)
  const editButton = () => preview.getByRole('button', { name: i18n.t('gpx.edit.action') }) as HTMLButtonElement
  const checks = preview.getAllByRole('checkbox') as HTMLInputElement[]

  // No course selected -> disabled.
  expect(editButton().disabled).toBe(true)

  // Two courses selected -> disabled with explicit single-course hint.
  fireEvent.click(checks[0])
  fireEvent.click(checks[1])
  expect(editButton().disabled).toBe(true)
  expect(preview.getByText(i18n.t('gpx.edit.singleRequired'))).toBeTruthy()

  // Save just the first course and reopen it as an independent draft.
  fireEvent.click(checks[1])
  expect(editButton().disabled).toBe(false)
  fireEvent.click(preview.getByRole('button', { name: i18n.t('gpx.save.review') }))
  const saveReview = within(screen.getByRole('dialog', { name: i18n.t('gpx.save.review') }))
  fireEvent.change(saveReview.getByRole('combobox'), { target: { value: 'hiking:' } })
  fireEvent.click(saveReview.getByRole('button', { name: i18n.t('gpx.save.confirm', { count: 1 }) }))
  await saveReview.findByText(i18n.t('gpx.save.saved'))
  expect(send).toHaveBeenCalledOnce()
  fireEvent.click(saveReview.getByRole('button', { name: i18n.t('common.back') }))

  // Re-select the already-saved first course and open Edit in Planner.
  fireEvent.click(checks[0])
  fireEvent.click(editButton())
  const draftReview = within(screen.getByRole('dialog', { name: i18n.t('gpx.edit.title') }))
  fireEvent.change(draftReview.getByRole('textbox'), { target: { value: 'Draft name' } })
  fireEvent.click(draftReview.getByRole('button', { name: i18n.t('common.back') }))
  fireEvent.click(preview.getByRole('button', { name: i18n.t('gpx.save.review') }))
  const completed = within(screen.getByRole('dialog', { name: i18n.t('gpx.save.review') }))
  expect(completed.getByText('Saved course')).toBeTruthy()
  expect(completed.queryByText('Draft name')).toBeNull()
  fireEvent.click(completed.getByRole('button', { name: i18n.t('common.back') }))
  fireEvent.click(editButton())
  const editReview = within(screen.getByRole('dialog', { name: i18n.t('gpx.edit.title') }))
  expect(editReview.getByDisplayValue('Draft name')).toBeTruthy()
  // Shows omitted standalone waypoint warning from mixed fixture.
  expect(editReview.getByText(i18n.t('gpx.edit.omittedWaypoints', { count: 1 }))).toBeTruthy()
  const confirm = editReview.getByRole('button', { name: i18n.t('gpx.edit.confirm') }) as HTMLButtonElement
  const nameInput = editReview.getByRole('textbox')
  fireEvent.change(nameInput, { target: { value: 'a'.repeat(201) } })
  expect(confirm.disabled).toBe(true)
  fireEvent.change(nameInput, { target: { value: '  Ridge Edit  ' } })
  expect(confirm.disabled).toBe(false)

  fireEvent.click(confirm)
  expect(await screen.findByTestId('map-destination')).toBeTruthy()
  expect(lastMapLocation).toEqual({ pathname: '/map', search: '', state: null })
  const staged = peekGpxPlannerHandoff('example')
  expect(staged?.draft.name).toBe('Ridge Edit')
  expect(staged?.draft.id).toBe('')
  expect(staged?.draft.segments[0].gpx_original).toBe(true)
  expect(staged?.selection.details.get(0)?.name).toBe('  Ridge Edit  ')
})

it('disables Edit in Planner with a visible reason when routing is unavailable while keeping preview and direct save usable', async () => {
  const preview = await openSelection(
    previewFile('<trk><type>hiking</type><trkseg><trkpt lat="0" lon="1"/><trkpt lat="0" lon="2"/></trkseg></trk>'),
    {
      routing: false,
      features: { routing: { configured: true, available: false, reason: 'missing_service' } },
    },
  )
  const editButton = preview.getByRole('button', { name: i18n.t('gpx.edit.action') }) as HTMLButtonElement
  const saveButton = preview.getByRole('button', { name: i18n.t('gpx.save.review') }) as HTMLButtonElement
  expect(editButton.disabled).toBe(true)
  expect(saveButton.disabled).toBe(false)
  expect(preview.getByText(i18n.t('map.plannerUnavailableTooltip'))).toBeTruthy()
})

it('restores the previous selection and shows the failure reason when returning from a failed planner handoff', async () => {
  vi.mocked(listRoutes).mockResolvedValue({ routes: [], total: 0, offset: 0, limit: 50 })
  const base = initialSelection({
    metadataName: 'Returned Tour',
    lines: [
      {
        id: 0,
        kind: 'trk',
        source: 1,
        part: 1,
        parts: 1,
        name: 'Returned Line',
        type: 'hiking',
        coordinates: [
          [11, 47],
          [11.01, 47.01],
        ],
        profile: [
          { dist_m: 0, ele_m: null },
          { dist_m: 1400, ele_m: null },
        ],
        distanceM: 1400,
      },
    ],
    waypoints: [],
    notices: [],
  })
  const customised = changeChoice(base, {
    kind: 'details',
    values: new Map([[0, { name: 'Custom Name', sport_type: 'hiking', sub_type: '', is_electric: false }]]),
  })
  stageGpxReturnSelection({ userId: 'example', selection: customised, reason: 'unavailable' })

  mount()
  const dialog = await screen.findByRole('dialog', { name: i18n.t('gpx.title') })
  expect(within(dialog).getAllByText('Returned Line').length).toBeGreaterThan(0)
  expect(within(dialog).getByRole('alert')).toHaveTextContent(i18n.t('gpx.error.plannerUnavailable'))
})
