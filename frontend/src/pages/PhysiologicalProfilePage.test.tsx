import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { USER_PROFILE_KEY } from '@/hooks/useUserProfile'
import type { SportZones } from '@/api/trainingZones'
import '@/i18n/i18n'
import { i18n } from '@/i18n/i18n'
import PhysiologicalProfilePage from './PhysiologicalProfilePage'

const addToast = vi.hoisted(() => vi.fn())
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))

const userPrefs = vi.hoisted(() => ({ locale: 'en', units: 'imperial' as 'metric' | 'imperial' }))
const updateUserProfileMock = vi.hoisted(() => vi.fn())
const fetchTrainingZonesMock = vi.hoisted(() => vi.fn())

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => userPrefs,
}))

vi.mock('@/api/settings', () => ({
  getUserProfile: vi.fn(async () => ({
    birth_date: null,
    gender: '',
    height_cm: 178,
    weight_kg: 70,
    ftp_w: 245,
    lthr_bpm: null,
    max_hr_bpm: null,
    resting_hr_bpm: null,
    max_hr_formula: null,
    max_hr_detected: null,
    effective_max_hr: 190,
  })),
  updateUserProfile: updateUserProfileMock,
}))

vi.mock('@/api/trainingZones', () => ({
  fetchTrainingZones: fetchTrainingZonesMock,
}))

vi.mock('@/components/zones/ZoneEditor', () => ({
  default: ({ sportZones }: { sportZones: SportZones }) => (
    <div>
      card {sportZones.sport}/{sportZones.sub_sport}
    </div>
  ),
}))

function renderPage(children: ReactNode) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>,
  )
  return queryClient
}

describe('PhysiologicalProfilePage units', () => {
  beforeEach(async () => {
    userPrefs.locale = 'en'
    userPrefs.units = 'imperial'
    updateUserProfileMock.mockReset()
    updateUserProfileMock.mockResolvedValue({})
    fetchTrainingZonesMock.mockReset()
    fetchTrainingZonesMock.mockResolvedValue({ sports: [] })
    await i18n.changeLanguage('en')
  })

  it('sends an explicit null when clearing a threshold', async () => {
    renderPage(<PhysiologicalProfilePage />)
    const ftp = await screen.findByDisplayValue('245')
    fireEvent.change(ftp, { target: { value: '' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save profile' }))
    await waitFor(() => expect(updateUserProfileMock).toHaveBeenCalled())
    expect(updateUserProfileMock.mock.calls[0][0].ftp_w).toBeNull()
  })

  it('refreshes the estimate hint on both charts even without a load job', async () => {
    const client = renderPage(<PhysiologicalProfilePage />)
    const keys = ['pmc-extended', 'pmc-split'].map(chart => ['analytics', chart, 'period'])
    for (const key of keys) client.setQueryData(key, {})
    const ftp = await screen.findByDisplayValue('245')
    fireEvent.change(ftp, { target: { value: '200' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save profile' }))
    await waitFor(() => {
      for (const key of keys) expect(client.getQueryState(key)?.isInvalidated).toBe(true)
    })
  })

  it('keeps unsaved changes while showing imported values and submits only the draft', async () => {
    const client = renderPage(<PhysiologicalProfilePage />)
    const ftp = await screen.findByDisplayValue('245')
    fireEvent.change(ftp, { target: { value: '260' } })
    act(() => {
      client.setQueryData(USER_PROFILE_KEY, { ftp_w: 255, height_cm: 182 })
    })
    await screen.findByDisplayValue('182')
    expect(ftp).toHaveValue(260)
    fireEvent.click(screen.getByRole('button', { name: 'Save profile' }))
    await waitFor(() => expect(updateUserProfileMock).toHaveBeenCalled())
    expect(updateUserProfileMock.mock.calls[0][0]).toEqual({ ftp_w: 260 })
  })

  it('reports a failed save and keeps the threshold for retry', async () => {
    updateUserProfileMock.mockRejectedValueOnce(new Error('save failed'))
    renderPage(<PhysiologicalProfilePage />)
    const ftp = await screen.findByDisplayValue('245')
    fireEvent.change(ftp, { target: { value: '260' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save profile' }))
    await waitFor(() =>
      expect(addToast).toHaveBeenCalledWith({ type: 'error', title: 'Could not save your profile', duration: 0 }),
    )
    expect(ftp).toHaveValue(260)
  })

  it('displays profile weight in user units and stores kg', async () => {
    renderPage(<PhysiologicalProfilePage />)

    const weightInput = await screen.findByLabelText('Weight (lb)')
    await waitFor(() => expect(weightInput).toHaveValue(154.3))

    fireEvent.change(weightInput, { target: { value: '176.4' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save profile' }))

    await waitFor(() => expect(updateUserProfileMock).toHaveBeenCalled())
    expect(updateUserProfileMock.mock.calls[0][0].weight_kg).toBeCloseTo(80, 1)
  })

  it('has a tab for each sub-sport and loads the zones again after a change of the profile', async () => {
    const sport = (sub_sport: number, sub_type: string): SportZones => ({
      sport: 2,
      sub_sport,
      sport_type: 'cycling',
      sub_type,
      sport_label: 'Radfahren',
      zones: {},
    })
    fetchTrainingZonesMock.mockResolvedValue({
      sports: [sport(0, 'generic'), sport(8, 'mountain'), sport(99, 'generic'), sport(98, 'some_new_kind')],
    })
    renderPage(<PhysiologicalProfilePage />)

    expect(await screen.findByText('card 2/0')).toBeInTheDocument()
    const tabs = screen.getAllByRole('button', { name: /^Cycling/ })
    expect(tabs.map(tab => tab.textContent)).toEqual([
      'Cycling',
      'Cycling (Mountainbike)',
      'Cycling (99)',
      'Cycling (some new kind)',
    ])
    fireEvent.click(tabs[1])
    expect(screen.getByText('card 2/8')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Save profile' }))
    await waitFor(() => expect(fetchTrainingZonesMock).toHaveBeenCalledTimes(2))
  })
})
