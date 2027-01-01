import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { EnrichmentSettings } from '@/api/types'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'
import { AutomatischeAnalysenSection } from './AnalysisSettingsSection'
import { ImportSettingsSection } from './ImportSettingsSection'
import { PhotoPreviewSection } from './PhotoPreviewSection'

const mocks = vi.hoisted(() => ({
  fetchEnrichmentSettings: vi.fn(),
  updateEnrichmentSettings: vi.fn(),
  getImportSettings: vi.fn(),
  updateImportSettings: vi.fn(),
  addToast: vi.fn(),
}))

const capabilities = {
  features: {
    geo_poi_enrichment: { configured: true, available: true },
    photo_embeddings: { configured: true, available: true },
  },
}

vi.mock('@/api/enrichment', async () => ({
  ...(await vi.importActual<typeof import('@/api/enrichment')>('@/api/enrichment')),
  fetchEnrichmentSettings: mocks.fetchEnrichmentSettings,
  updateEnrichmentSettings: mocks.updateEnrichmentSettings,
}))
vi.mock('@/api/importWizard', async () => ({
  ...(await vi.importActual<typeof import('@/api/importWizard')>('@/api/importWizard')),
  getImportSettings: mocks.getImportSettings,
  updateImportSettings: mocks.updateImportSettings,
}))
vi.mock('@/api/routes', () => ({ getCapabilities: async () => capabilities }))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: capabilities }) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ isAdmin: false }) }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast }) }))

const enrichment = {
  summit_detection_radius_m: 50,
  video_clip_frames: 4,
  route_duplicate_hausdorff_m: 100,
  route_duplicate_length_diff_km: 0.5,
  phash_threshold_bits: 3,
  climb_min_gradient_pct: 3,
} as EnrichmentSettings

const importSettings = { conflict_strategy: 'skip', gps_duplicate_threshold: 80, fusion_time_window_min: 45 }

function renderSection(section: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(
    <I18nProvider>
      <MemoryRouter>
        <QueryClientProvider client={client}>{section}</QueryClientProvider>
      </MemoryRouter>
    </I18nProvider>,
  )
  return client
}

async function slider(label: string) {
  const input = await screen.findByRole('slider', { name: label })
  await waitFor(() => expect(input).toBeEnabled())
  return input as HTMLInputElement
}

function move(input: HTMLInputElement, value: number) {
  fireEvent.change(input, { target: { value: String(value) } })
}

describe('settings sliders', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
    mocks.fetchEnrichmentSettings.mockResolvedValue(enrichment)
    mocks.updateEnrichmentSettings.mockImplementation(async (patch: object) => ({ ...enrichment, ...patch }))
    mocks.getImportSettings.mockResolvedValue(importSettings)
    mocks.updateImportSettings.mockImplementation(async (next: object) => next)
  })

  it('stores the summit radius at the end of a touch', async () => {
    renderSection(<AutomatischeAnalysenSection />)
    const radius = await slider('Summit detection radius')

    move(radius, 80)
    fireEvent.touchEnd(radius)

    await waitFor(() => expect(mocks.updateEnrichmentSettings).toHaveBeenCalledWith({ summit_detection_radius_m: 80 }))
    expect(mocks.updateEnrichmentSettings).toHaveBeenCalledTimes(1)
  })

  it.each([
    ['ArrowUp', 5],
    ['PageDown', 2],
    ['End', 10],
  ])('stores the number of video frames after the key %s', async (key, frames) => {
    renderSection(<PhotoPreviewSection />)
    const input = await slider('Video analysis: frames for AI image search')

    move(input, frames)
    fireEvent.keyUp(input, { key })

    await waitFor(() => expect(mocks.updateEnrichmentSettings).toHaveBeenCalledWith({ video_clip_frames: frames }))
  })

  it.each([
    ['GPS duplicate threshold', 'ArrowUp', 85, { gps_duplicate_threshold: 85 }],
    ['Time window for comparing recordings', 'Home', 5, { fusion_time_window_min: 5 }],
  ])('stores "%s" after the key %s with the other settings', async (label, key, value, patch) => {
    renderSection(<ImportSettingsSection />)
    const input = await slider(label)

    move(input, value)
    fireEvent.keyUp(input, { key })

    await waitFor(() => expect(mocks.updateImportSettings).toHaveBeenCalled())
    expect(mocks.updateImportSettings.mock.lastCall?.[0]).toEqual({ ...importSettings, ...patch })
  })

  it('stores nothing when a slider is only passed by or returns to its value', async () => {
    renderSection(<ImportSettingsSection />)
    const hausdorff = await slider('Max. GPS deviation (Hausdorff)')

    fireEvent.pointerUp(hausdorff)
    fireEvent.keyUp(hausdorff, { key: 'Tab' })
    fireEvent.blur(hausdorff)
    move(hausdorff, 150)
    move(hausdorff, 100)
    fireEvent.pointerUp(hausdorff)
    fireEvent.blur(hausdorff)
    // The first request is the one for a real change.
    move(hausdorff, 120)
    fireEvent.pointerUp(hausdorff)
    fireEvent.blur(hausdorff)

    await waitFor(() => expect(mocks.updateEnrichmentSettings).toHaveBeenCalled())
    expect(mocks.updateEnrichmentSettings.mock.calls).toEqual([[{ route_duplicate_hausdorff_m: 120 }]])
  })

  it('shows the stored value again and reports it when saving fails', async () => {
    mocks.updateImportSettings.mockRejectedValue(new Error('offline'))
    renderSection(<ImportSettingsSection />)
    const gps = await slider('GPS duplicate threshold')

    move(gps, 90)
    fireEvent.pointerUp(gps)

    await waitFor(() => expect(gps).toHaveValue('80'))
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'error', title: 'Setting could not be saved', duration: 0 })
  })

  it('keeps a change that is still being saved in the next one', async () => {
    let finishFirst = () => {}
    mocks.updateImportSettings.mockImplementationOnce(
      next => new Promise(resolve => (finishFirst = () => resolve(next))),
    )
    renderSection(<ImportSettingsSection />)
    const gps = await slider('GPS duplicate threshold')

    move(gps, 90)
    fireEvent.pointerUp(gps)
    await waitFor(() => expect(mocks.updateImportSettings).toHaveBeenCalledTimes(1))
    await userEvent.selectOptions(screen.getByRole('combobox'), 'replace_all')
    finishFirst()

    await waitFor(() => expect(mocks.updateImportSettings).toHaveBeenCalledTimes(2))
    expect(mocks.updateImportSettings.mock.lastCall?.[0]).toEqual({
      ...importSettings,
      gps_duplicate_threshold: 90,
      conflict_strategy: 'replace_all',
    })
  })

  it('keeps the newest slider position when an earlier save has the same value', async () => {
    const finishes: Array<() => void> = []
    mocks.updateImportSettings.mockImplementation(next => new Promise(resolve => finishes.push(() => resolve(next))))
    renderSection(<ImportSettingsSection />)
    const gps = await slider('GPS duplicate threshold')
    const save = (value: number) => {
      move(gps, value)
      fireEvent.pointerUp(gps)
    }

    save(90)
    await waitFor(() => expect(finishes).toHaveLength(1))
    save(95)
    save(90)
    await act(async () => finishes[0]())
    await waitFor(() => expect(finishes).toHaveLength(2))
    await act(async () => finishes[1]())
    await waitFor(() => expect(finishes).toHaveLength(3))
    expect(gps).toHaveValue('90')

    save(95)
    await act(async () => finishes[2]())
    await waitFor(() => expect(finishes).toHaveLength(4))
    await act(async () => finishes[3]())
    expect(mocks.updateImportSettings.mock.calls.map(([settings]) => settings.gps_duplicate_threshold)).toEqual([
      90, 95, 90, 95,
    ])
    await waitFor(() => expect(gps).toHaveValue('95'))
  })

  it('locks the import settings until they are read and offers to read them again', async () => {
    mocks.getImportSettings.mockRejectedValueOnce(new Error('offline'))
    renderSection(<ImportSettingsSection />)

    expect(await screen.findByRole('alert')).toHaveTextContent('Settings could not be loaded.')
    expect(screen.getByRole('combobox')).toBeDisabled()
    expect(screen.getByRole('slider', { name: 'GPS duplicate threshold' })).toBeDisabled()
    expect(screen.getByRole('slider', { name: 'Time window for comparing recordings' })).toBeDisabled()

    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))

    await waitFor(() => expect(screen.getByRole('combobox')).toBeEnabled())
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('stores a value that was set without pointer or key, and each value once', async () => {
    renderSection(<PhotoPreviewSection />)
    const input = await slider('Video analysis: frames for AI image search')
    // All that a screen reader on a phone may send.
    const set = (value: string) => {
      fireEvent.input(input, { target: { value } })
      fireEvent(input, new Event('change', { bubbles: true }))
    }

    set('6')
    await waitFor(() => expect(mocks.updateEnrichmentSettings).toHaveBeenCalledWith({ video_clip_frames: 6 }))
    // A pointer sends the same and then its release.
    set('8')
    fireEvent.pointerUp(input)

    await waitFor(() => expect(mocks.updateEnrichmentSettings).toHaveBeenLastCalledWith({ video_clip_frames: 8 }))
    expect(mocks.updateEnrichmentSettings).toHaveBeenCalledTimes(2)
  })

  it('follows the stored value again after a slider was moved and moved back', async () => {
    const client = renderSection(<ImportSettingsSection />)
    const hausdorff = await slider('Max. GPS deviation (Hausdorff)')

    move(hausdorff, 150)
    move(hausdorff, 100)
    fireEvent.pointerUp(hausdorff)
    act(() => {
      client.setQueryData(['enrichment-settings'], { ...enrichment, route_duplicate_hausdorff_m: 130 })
    })

    await waitFor(() => expect(hausdorff).toHaveValue('130'))
  })

  it.each([
    ['GPS duplicate threshold', mocks.getImportSettings, mocks.updateImportSettings, importSettings, 90],
    ['Max. GPS deviation (Hausdorff)', mocks.fetchEnrichmentSettings, mocks.updateEnrichmentSettings, enrichment, 150],
  ])('keeps the saved value of "%s" when an older read answers late', async (label, read, save, stored, value) => {
    const client = renderSection(<ImportSettingsSection />)
    const input = await slider(label)
    let answer = () => {}
    read.mockImplementationOnce(() => new Promise(resolve => (answer = () => resolve(stored))))
    act(() => {
      void client.refetchQueries()
    })
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2))

    move(input, value)
    fireEvent.pointerUp(input)
    await waitFor(() => expect(save).toHaveBeenCalled())
    await waitFor(() => expect(client.isMutating()).toBe(0))
    await act(async () => {
      answer()
      await new Promise(resolve => setTimeout(resolve, 0))
    })

    expect(input).toHaveValue(String(value))
  })

  it('reads the values of the sliders out with their unit', async () => {
    renderSection(<ImportSettingsSection />)

    expect(await slider('GPS duplicate threshold')).toHaveAttribute('aria-valuetext', '80 %')
    expect(await slider('Time window for comparing recordings')).toHaveAttribute('aria-valuetext', '45 min')
    expect(await slider('Max. GPS deviation (Hausdorff)')).toHaveAttribute('aria-valuetext', '100 m')
  })

  it('locks thresholds and switches when the settings cannot be read', async () => {
    mocks.fetchEnrichmentSettings.mockRejectedValue(new Error('offline'))
    renderSection(<AutomatischeAnalysenSection />)
    await screen.findByRole('alert')

    for (const field of screen.getAllByRole('spinbutton')) {
      expect(field).toBeDisabled()
      fireEvent.blur(field)
    }
    for (const toggle of screen.getAllByRole('switch')) expect(toggle).toBeDisabled()
    expect(screen.getAllByRole('spinbutton')).toHaveLength(3)
    expect(mocks.updateEnrichmentSettings).not.toHaveBeenCalled()
  })

  it('stores a typed threshold but never an emptied one', async () => {
    renderSection(<AutomatischeAnalysenSection />)
    const gradient = await screen.findByLabelText('Min. climb gradient')
    await waitFor(() => expect(gradient).toBeEnabled())

    await userEvent.clear(gradient)
    await userEvent.tab()
    expect(gradient).toHaveValue(3)
    expect(mocks.updateEnrichmentSettings).not.toHaveBeenCalled()

    await userEvent.clear(gradient)
    await userEvent.type(gradient, '4.5')
    await userEvent.tab()

    await waitFor(() => expect(mocks.updateEnrichmentSettings).toHaveBeenCalledWith({ climb_min_gradient_pct: 4.5 }))
    expect(mocks.updateEnrichmentSettings).toHaveBeenCalledTimes(1)
  })

  it.each([
    ['analysis', <AutomatischeAnalysenSection key="analysis" />],
    ['photo', <PhotoPreviewSection key="photo" />],
    ['import', <ImportSettingsSection key="import" />],
  ])('offers to read the settings again in the %s section', async (_name, section) => {
    mocks.fetchEnrichmentSettings.mockRejectedValueOnce(new Error('offline'))
    renderSection(section)

    expect(await screen.findByRole('alert')).toHaveTextContent('Settings could not be loaded.')
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))

    await waitFor(() => expect(screen.queryByRole('alert')).not.toBeInTheDocument())
    expect(mocks.fetchEnrichmentSettings).toHaveBeenCalledTimes(2)
  })
})
