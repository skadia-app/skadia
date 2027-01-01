import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { describe, expect, it, vi } from 'vitest'
import ActivityFilters, {
  EMPTY_FILTERS,
  filtersToApiParams,
  filtersToParams,
  paramsToFilters,
  type ActivityFilterState,
} from '../ActivityFilters'
import { GlobalSportSettingsProvider } from '@/lib/globalSportSettings'
import { fetchGear } from '@/api/gear'
import { fetchDevices } from '@/api/hardware'
import { fetchTags } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import { displayTagName } from '@/lib/i18nDisplay'

vi.mock('@/api/stats', () => ({
  fetchSportTypeStats: vi.fn(async () => []),
}))
vi.mock('@/api/tags', () => ({ fetchTags: vi.fn(async () => []) }))
vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))
vi.mock('@/api/hardware', () => ({ fetchDevices: vi.fn(async () => []) }))

function renderFilters(filters: ActivityFilterState = EMPTY_FILTERS, onChange = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <GlobalSportSettingsProvider>
        <ActivityFilters filters={filters} onChange={onChange} />
      </GlobalSportSettingsProvider>
    </QueryClientProvider>,
  )
  return onChange
}

describe('ActivityFilters commute modifier', () => {
  it('serializes commute filters through URL and API params', () => {
    const filters: ActivityFilterState = { ...EMPTY_FILTERS, isCommute: true }

    expect(filtersToParams(filters).get('commute')).toBe('true')
    expect(paramsToFilters(new URLSearchParams('commute=false')).isCommute).toBe(false)
    expect(filtersToApiParams(filters)).toEqual(expect.objectContaining({ isCommute: true }))
  })

  it('serializes pending lift review filters through URL and API params', () => {
    const filters: ActivityFilterState = { ...EMPTY_FILTERS, liftReviewPending: true }

    expect(filtersToParams(filters).get('lift_review')).toBe('pending')
    expect(paramsToFilters(new URLSearchParams('lift_review=pending')).liftReviewPending).toBe(true)
    expect(filtersToApiParams(filters)).toEqual(expect.objectContaining({ liftReview: 'pending' }))
  })

  it('serializes open value review filters through URL and API params', () => {
    const filters: ActivityFilterState = { ...EMPTY_FILTERS, valueReviewOpen: true }

    expect(filtersToParams(filters).get('value_review')).toBe('open')
    expect(paramsToFilters(new URLSearchParams('value_review=open')).valueReviewOpen).toBe(true)
    expect(filtersToApiParams(filters)).toEqual(expect.objectContaining({ valueReview: 'open' }))
  })

  it('serializes country filters through URL and API params', () => {
    const filters: ActivityFilterState = { ...EMPTY_FILTERS, countryCodes: ['CH', 'IT'] }

    expect(filtersToParams(filters).get('countries')).toBe('CH,IT')
    expect(paramsToFilters(new URLSearchParams('countries=ch,IT,bad')).countryCodes).toEqual(['CH', 'IT'])
    expect(filtersToApiParams(filters)).toEqual(expect.objectContaining({ countryCodes: ['CH', 'IT'] }))
  })

  it('keeps partial country code input typeable while publishing valid codes', () => {
    const onChange = renderFilters()

    fireEvent.click(screen.getAllByRole('button', { name: /Filter/ })[0])
    const input = screen.getByPlaceholderText('CH, IT')

    fireEvent.change(input, { target: { value: 'C' } })
    expect(input).toHaveValue('C')
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ countryCodes: [] }))

    fireEvent.change(input, { target: { value: 'CH' } })
    expect(input).toHaveValue('CH')
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ countryCodes: ['CH'] }))
  })

  it('shows commute as a sport modifier in the filter popover', () => {
    renderFilters()

    fireEvent.click(screen.getAllByRole('button', { name: /Filter/ })[0])

    expect(screen.getByLabelText(/Pendeln/)).toBeInTheDocument()
  })

  it('labels the generic electric filter as E-Antrieb', () => {
    renderFilters({ ...EMPTY_FILTERS, isElectric: true })

    expect(screen.getByText('Nur E-Antrieb')).toBeInTheDocument()

    fireEvent.click(screen.getAllByRole('button', { name: /Filter/ })[0])
    expect(screen.getAllByLabelText(/E-Antrieb/).length).toBeGreaterThan(0)
    expect(screen.queryByLabelText(/E-Bike/)).not.toBeInTheDocument()
  })

  it('shows pending lift review as a direct filter option and chip', () => {
    const onChange = renderFilters({ ...EMPTY_FILTERS, liftReviewPending: true })

    expect(screen.getByText('Liftprüfung offen')).toBeInTheDocument()

    fireEvent.click(screen.getAllByRole('button', { name: /Filter/ })[0])
    fireEvent.click(screen.getByLabelText('Liftprüfung offen'))

    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({ liftReviewPending: false }))
  })

  it('shows open value review as a direct filter option and chip', () => {
    const onChange = renderFilters({ ...EMPTY_FILTERS, valueReviewOpen: true })

    expect(screen.getByText('Wertprüfung offen')).toBeInTheDocument()

    fireEvent.click(screen.getAllByRole('button', { name: /Filter/ })[0])
    fireEvent.click(screen.getByLabelText('Wertprüfung offen'))

    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({ valueReviewOpen: false }))
  })
})

// jsdom has no scrollIntoView, which the open list calls.
Element.prototype.scrollIntoView = vi.fn()

describe('ActivityFilters restored from the URL', () => {
  const id = (n: number) => `00000000-0000-4000-8000-00000000000${n}`
  const url =
    `include_tags=${id(1)},${id(2)}&exclude_tags=${id(3)}&include_gear=${id(4)}&exclude_gear=${id(5)}` +
    `&include_devices=${id(6)}&exclude_devices=${id(7)}`

  it('keeps tags, gear and devices in the URL and in the request', () => {
    const filters = paramsToFilters(new URLSearchParams(url))

    expect(filtersToParams(filters).toString()).toBe(new URLSearchParams(url).toString())
    expect(filtersToApiParams(filters)).toEqual(
      expect.objectContaining({
        includeTags: [id(1), id(2)],
        excludeTags: [id(3)],
        includeGear: [id(4)],
        excludeGear: [id(5)],
        includeDevices: [id(6)],
        excludeDevices: [id(7)],
      }),
    )
  })

  it('takes each id once and leaves out other text', () => {
    const filters = paramsToFilters(
      new URLSearchParams(`include_tags=${id(1)},,tag-one,${id(1)}&exclude_tags=${id(1)},${id(2)}`),
    )

    expect(filters.tagFilters.map(f => [f.id, f.state])).toEqual([
      [id(1), 'include'],
      [id(2), 'exclude'],
    ])
  })

  it('reads an id in either case as the same one', () => {
    const upper = 'AAAAAAAA-0000-4000-8000-000000000001'
    const filters = paramsToFilters(new URLSearchParams(`include_tags=${upper}&exclude_tags=${upper.toLowerCase()}`))

    expect(filters.tagFilters.map(f => [f.id, f.state])).toEqual([[upper.toLowerCase(), 'include']])
  })

  it('does not call a tag unknown when the list cannot be loaded', async () => {
    vi.mocked(fetchTags).mockRejectedValue(new Error('offline'))
    renderFilters(paramsToFilters(new URLSearchParams(`include_tags=${id(1)}`)))

    await waitFor(() => expect(fetchTags).toHaveBeenCalled())
    await new Promise(resolve => setTimeout(resolve, 20))
    expect(screen.getByRole('button', { name: /…/ })).toBeInTheDocument()
  })

  it('shows a restored filter as chosen in the list', async () => {
    vi.mocked(fetchTags).mockResolvedValue([
      { id: id(1), name: 'Synthetic tag', color: '#10b981', activity_count: 2 },
    ] as Awaited<ReturnType<typeof fetchTags>>)
    const filters = paramsToFilters(new URLSearchParams(`exclude_tags=${id(1)}`))
    const onChange = renderFilters(filters)

    fireEvent.click(screen.getAllByRole('button', { name: /Filter/ })[0])
    fireEvent.focus(screen.getAllByRole('textbox').find(el => /ag/.test(el.getAttribute('placeholder') ?? ''))!)
    const entries = await screen.findAllByRole('button', { name: /Synthetic tag/ })
    expect(entries).toHaveLength(2)
    fireEvent.click(entries[0])
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ tagFilters: [] }))
  })

  it('names the chips once the lists are loaded and an id without an entry as unknown', async () => {
    vi.mocked(fetchTags).mockResolvedValue([
      { id: id(1), name: 'Synthetic tag', color: '#10b981' },
      { id: id(3), name: 'Pendeln', color: '#3b82f6', is_system: true, system_code: 'is_commute' },
    ] as Awaited<ReturnType<typeof fetchTags>>)
    vi.mocked(fetchGear).mockResolvedValue([
      { id: id(4), name: 'Synthetic bike', type: 'bike', is_retired: false },
      { id: id(5), name: 'Retired shoes', type: 'shoes', is_retired: true },
    ] as Awaited<ReturnType<typeof fetchGear>>)
    vi.mocked(fetchDevices).mockResolvedValue([
      { id: id(6), type: 'recorder', custom_name: 'Synthetic recorder' },
      { id: id(7), type: 'sensor', product_name: 'Synthetic sensor', device_types: ['app_running_power'] },
    ] as Awaited<ReturnType<typeof fetchDevices>>)
    const filters = paramsToFilters(new URLSearchParams(url))
    const onChange = renderFilters(filters)

    for (const name of [
      'Synthetic tag',
      `^${displayTagName({ name: 'Pendeln', is_system: true, system_code: 'is_commute' }, i18n.t)}`,
      'Synthetic bike',
      'Retired shoes',
      'Synthetic recorder',
      'Synthetic sensor \\(App\\)',
    ]) {
      expect(await screen.findByRole('button', { name: new RegExp(name) })).toBeInTheDocument()
    }

    // The first click excludes the unknown tag, as for any other.
    fireEvent.click(await screen.findByText(i18n.t('activityOperations.filters.unknownTag')))
    expect(onChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        tagFilters: filters.tagFilters.map(f => (f.id === id(2) ? { ...f, state: 'exclude' } : f)),
      }),
    )
  })

  it('does not load the lists for filters with names', () => {
    vi.mocked(fetchTags).mockClear()
    renderFilters({ ...EMPTY_FILTERS, tagFilters: [{ id: id(1), name: 'Named', color: '#fff', state: 'include' }] })

    expect(screen.getByRole('button', { name: /Named/ })).toBeInTheDocument()
    expect(fetchTags).not.toHaveBeenCalled()
  })
})
