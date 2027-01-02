import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import RouteSuggestionDialog from '../RouteSuggestionDialog'
import { ToastProvider } from '@/lib/toast'
import { fetchAllProfiles } from '@/api/routingProfiles'
import type { ProfileConfig } from '@/lib/routingProfiles'
import { suggestRoute } from '@/api/routes'

const mockUserPrefs = vi.hoisted((): { locale: string; units: 'metric' | 'imperial' } => ({
  locale: 'de',
  units: 'metric',
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
}))

vi.mock('@/api/routingProfiles', () => ({
  fetchAllProfiles: vi.fn().mockResolvedValue({
    profiles: [
      {
        id: 'profile-cycling',
        name: 'trekking',
        engine: 'badrouter',
        base_profile: 'trekking',
        sport_types: ['cycling'],
        predicates: [{ sport: 'cycling' }],
        source: 'system',
        config: null,
        editable: false,
      },
    ],
  }),
}))

vi.mock('@/api/routes', () => ({
  suggestRoute: vi.fn().mockResolvedValue({ suggestions: [], partial_search: false }),
}))

const mockSuggestRoute = suggestRoute as ReturnType<typeof vi.fn>

function renderDialog(plannerProfile?: ProfileConfig) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <RouteSuggestionDialog plannerProfile={plannerProfile} start={[10, 48]} onClose={vi.fn()} onResult={vi.fn()} />
      </ToastProvider>
    </QueryClientProvider>,
  )
}

async function clickSubmit() {
  const button = await screen.findByRole('button', { name: 'Route vorschlagen' })
  await waitFor(() => expect(button).toBeEnabled())
  fireEvent.click(button)
}

describe('RouteSuggestionDialog modifier controls', () => {
  beforeEach(() => {
    mockUserPrefs.locale = 'de'
    mockUserPrefs.units = 'metric'
    mockSuggestRoute.mockClear()
  })

  it.each([
    ['mtb', 'mountain'],
    ['gravel', 'gravel_cycling'],
  ])('takes the subtype from the %s base profile once loaded', async (profile, sub_type) => {
    const base = (await fetchAllProfiles()).profiles[0]
    vi.mocked(fetchAllProfiles).mockResolvedValueOnce({
      profiles: [{ ...base, base_profile: profile, predicates: [{ sport: 'cycling', sub_type }] }],
    })
    renderDialog({ profile })
    await clickSubmit()
    await waitFor(() => expect(mockSuggestRoute).toHaveBeenCalledWith(expect.objectContaining({ profile, sub_type })))
  })

  it.each([
    { sport_types: ['running'], predicates: undefined, sub_type: undefined },
    { sport_types: ['running'], predicates: [], sub_type: undefined },
    { sport_types: ['cycling'], predicates: [{ sport: 'running', sub_type: 'trail' }], sub_type: 'trail' },
  ])('prefers the saved sport mapping over the cycling base (%j)', async ({ sport_types, predicates, sub_type }) => {
    const profile_config = { profile: 'trekking', sport_types, ...(predicates && { predicates }) }
    renderDialog(profile_config)
    await clickSubmit()
    await waitFor(() =>
      expect(mockSuggestRoute).toHaveBeenCalledWith(
        expect.objectContaining({ sport_type: 'running', sub_type, profile_config }),
      ),
    )
  })

  it('sends the selected ID instead of resolving a custom name as a system key', async () => {
    const base = (await fetchAllProfiles()).profiles[0]
    vi.mocked(fetchAllProfiles).mockResolvedValueOnce({
      profiles: [base, { ...base, id: 'second', source: 'user', editable: true }],
    })
    renderDialog()
    const select = await screen.findByRole('combobox', { name: /Routing-Profil/ })
    fireEvent.change(select, { target: { value: 'second' } })
    await clickSubmit()
    await waitFor(() =>
      expect(mockSuggestRoute).toHaveBeenCalledWith(expect.objectContaining({ profile_id: 'second' })),
    )
  })

  it('lets a saved Gravel profile drop its S0 limit and change the inherited hiking limit', async () => {
    const base = (await fetchAllProfiles()).profiles[0]
    const gravel = {
      ...base,
      base_profile: 'gravel',
      predicates: [{ sport: 'cycling', sub_type: 'gravel_cycling' }],
      config: { max_mtb_scale: 1, max_sac_scale: 1 },
    }
    vi.mocked(fetchAllProfiles).mockResolvedValueOnce({
      profiles: [gravel, { ...gravel, id: 'legacy', source: 'user', config: { max_mtb_scale: 0 } }],
    })
    renderDialog({ profile: 'gravel' })
    const profile = await screen.findByLabelText('Routing-Profil')
    expect(await screen.findByLabelText(/MTB-Skala/)).toHaveValue('1')
    expect(screen.getByLabelText(/SAC-Skala/)).toHaveValue('1')
    fireEvent.change(profile, { target: { value: 'legacy' } })
    const mtb = screen.getByLabelText(/MTB-Skala/)
    const sac = screen.getByLabelText(/SAC-Skala/)
    expect(mtb).toHaveValue('0')
    expect(sac).toHaveValue('1')
    fireEvent.change(mtb, { target: { value: '-1' } })
    fireEvent.change(sac, { target: { value: '2' } })
    await clickSubmit()
    await waitFor(() =>
      expect(mockSuggestRoute).toHaveBeenCalledWith(
        expect.objectContaining({ profile_id: 'legacy', max_mtb_scale: -1, max_sac_scale: 2 }),
      ),
    )
  })

  it('hides an explicitly unlimited Gravel grade after leaving a planner snapshot', async () => {
    const base = (await fetchAllProfiles()).profiles[0]
    vi.mocked(fetchAllProfiles).mockResolvedValueOnce({
      profiles: [{ ...base, base_profile: 'gravel', config: { max_mtb_scale: -1, max_sac_scale: 1 } }],
    })
    renderDialog({ profile: 'gravel', max_mtb_scale: 0, max_sac_scale: 2 })
    const profile = await screen.findByLabelText('Routing-Profil')
    fireEvent.change(screen.getByLabelText(/MTB-Skala/), { target: { value: '3' } })
    fireEvent.change(screen.getByLabelText(/SAC-Skala/), { target: { value: '-1' } })
    fireEvent.change(profile, { target: { value: base.id } })
    expect(screen.queryByLabelText(/MTB-Skala/)).not.toBeInTheDocument()
    expect(screen.getByLabelText(/SAC-Skala/)).toHaveValue('1')
    await clickSubmit()
    await waitFor(() => expect(mockSuggestRoute).toHaveBeenCalled())
    expect(mockSuggestRoute.mock.calls[0][0].max_mtb_scale).toBeUndefined()
    expect(mockSuggestRoute.mock.calls[0][0].max_sac_scale).toBe(1)
  })

  it('discards a difficulty override when the sport changes even if the same profile matches', async () => {
    renderDialog({ profile: 'trekking', max_sac_scale: 2 })
    fireEvent.change(await screen.findByLabelText(/SAC-Skala/), { target: { value: '0' } })
    fireEvent.change(screen.getByLabelText('Sportart'), { target: { value: 'cycling::gravel_cycling' } })
    expect(screen.getByLabelText(/SAC-Skala/)).toHaveValue('2')
    await clickSubmit()
    await waitFor(() =>
      expect(mockSuggestRoute).toHaveBeenCalledWith(
        expect.objectContaining({ sub_type: 'gravel_cycling', max_sac_scale: 2 }),
      ),
    )
  })

  it('can suggest with the planner settings after the catalogue entry is gone', async () => {
    renderDialog({ profile: 'trekking', profile_id: 'gone', turn_cost: 13 })
    await clickSubmit()
    await waitFor(() =>
      expect(mockSuggestRoute).toHaveBeenCalledWith(
        expect.objectContaining({
          profile: 'trekking',
          profile_config: { profile: 'trekking', turn_cost: 13 },
        }),
      ),
    )
  })

  it('hides non-routing modifiers from the normal suggestion form', () => {
    renderDialog()

    expect(screen.getByText('E-Bike')).toBeInTheDocument()
    expect(screen.queryByText('Indoor')).not.toBeInTheDocument()
    expect(screen.queryByText('Virtuell')).not.toBeInTheDocument()
    expect(screen.queryByText('Pendeln')).not.toBeInTheDocument()
    expect(screen.queryByText('Rundtour')).not.toBeInTheDocument()
  })

  it('allows target distances up to 100 km', () => {
    renderDialog()

    expect(screen.getByLabelText('Zieldistanz')).toHaveAttribute('max', '100')
    expect(screen.getByLabelText('Zieldistanz Slider')).toHaveAttribute('max', '100')
    expect(screen.getByText('100 km')).toBeInTheDocument()
  })

  it('shows distance controls in miles for imperial users while preserving the same meter bounds', () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'

    renderDialog()

    expect(screen.getByLabelText('Zieldistanz')).toHaveAttribute('min', '0.621')
    expect(screen.getByLabelText('Zieldistanz')).toHaveAttribute('max', '62.137')
    expect(screen.getByLabelText('Zieldistanz Slider')).toHaveAttribute('max', '62.137')
    expect(screen.getByText('62.137 mi')).toBeInTheDocument()
  })

  it('submits unchanged imperial distance without altering the stored meter target', async () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'

    renderDialog()

    await clickSubmit()

    await waitFor(() => expect(mockSuggestRoute).toHaveBeenCalled())
    expect(mockSuggestRoute).toHaveBeenCalledWith(expect.objectContaining({ target_distance_m: 20_000 }))
  })

  it('clamps imperial min and max interactions to the meter contract', async () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'

    const { rerender } = renderDialog()
    const slider = screen.getByLabelText('Zieldistanz Slider')
    fireEvent.change(slider, { target: { value: '0.621' } })
    await clickSubmit()

    await waitFor(() => expect(mockSuggestRoute).toHaveBeenCalled())
    expect(mockSuggestRoute).toHaveBeenLastCalledWith(expect.objectContaining({ target_distance_m: 1000 }))

    mockSuggestRoute.mockClear()
    rerender(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}
      >
        <ToastProvider>
          <RouteSuggestionDialog start={[10, 48]} onClose={vi.fn()} onResult={vi.fn()} />
        </ToastProvider>
      </QueryClientProvider>,
    )
    fireEvent.change(screen.getByLabelText('Zieldistanz Slider'), { target: { value: '62.137' } })
    await clickSubmit()

    await waitFor(() => expect(mockSuggestRoute).toHaveBeenCalled())
    expect(mockSuggestRoute).toHaveBeenLastCalledWith(expect.objectContaining({ target_distance_m: 100_000 }))
  })
})
