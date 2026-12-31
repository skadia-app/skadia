import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchActiveJobs } from '@/api/jobs'
import { i18n } from '@/i18n/i18n'
import { GeocodingFallbackSection } from './GeocodingSettingsSections'

const enrichment = vi.hoisted(() => ({
  provider: 'photon',
  url: null as string | null,
  mutate: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/lib/useEnrichmentSettings', () => ({
  useEnrichmentSettings: () => ({
    settings: {
      geocode_fallback_provider: enrichment.provider,
      geocode_fallback_url: enrichment.url,
      geocode_fallback_timeout_s: 5,
    },
    isLoading: false,
    isError: false,
    mutation: { mutate: enrichment.mutate, isPending: false },
  }),
}))

vi.mock('@/api/enrichment', () => ({
  fetchGeocodingGap: vi.fn(async () => ({ count: 3 })),
  startGeocodingBackfill: vi.fn(async () => ({ job_id: 'job-1', total: 3 })),
}))

// Never answers, so the list holds only what the page and the test put there.
vi.mock('@/api/jobs', () => ({ fetchActiveJobs: vi.fn(() => new Promise(() => {})) }))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: enrichment.addToast }) }))

interface JobList {
  jobs: { id: string; progress_current?: number }[]
  pending_enrichments: number
}

async function startBackfill(known: JobList) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['active-jobs'], known)
  render(
    <QueryClientProvider client={client}>
      <GeocodingFallbackSection />
    </QueryClientProvider>,
  )
  const button = await screen.findByRole('button', {
    name: i18n.t('settingsPage.geocoding.backfill.button'),
  })
  await waitFor(() => expect(button).toBeEnabled())
  fireEvent.click(button)
  // The page follows the job as soon as it is started.
  await waitFor(() => expect(fetchActiveJobs).toHaveBeenCalled())
  return client.getQueryData<JobList>(['active-jobs'])
}

describe('starting a geocoding run', () => {
  beforeEach(() => {
    vi.mocked(fetchActiveJobs).mockClear()
  })

  it('adds the job to the list at once', async () => {
    const list = await startBackfill({ jobs: [{ id: 'other' }], pending_enrichments: 2 })
    expect(list?.jobs.map(job => job.id)).toEqual(['other', 'job-1'])
    expect(list?.pending_enrichments).toBe(2)
  })

  it('keeps the entry of a list that already contains the job', async () => {
    const known = { jobs: [{ id: 'job-1', progress_current: 2 }], pending_enrichments: 0 }
    expect(await startBackfill(known)).toEqual(known)
  })
})

function renderSection(provider: string, url: string | null) {
  enrichment.provider = provider
  enrichment.url = url
  enrichment.mutate.mockClear()
  render(
    <QueryClientProvider client={new QueryClient()}>
      <GeocodingFallbackSection />
    </QueryClientProvider>,
  )
}

// Chooses a service; the server answers with the given address.
function chooseProvider(value: string, answeredUrl: string | null) {
  enrichment.addToast.mockClear()
  enrichment.mutate.mockImplementationOnce((_patch, options) =>
    options.onSuccess({ geocode_fallback_provider: value, geocode_fallback_url: answeredUrl }),
  )
  fireEvent.change(screen.getByLabelText(i18n.t('settingsPage.geocoding.providerLabel')), { target: { value } })
  return enrichment.mutate.mock.calls.map(call => call[0])
}

describe('server address of the place detection', () => {
  it.each([
    ['nominatim', 'https://nominatim.openstreetmap.org/reverse'],
    ['photon', 'https://photon.komoot.io/reverse'],
  ])('shows the full address of %s as the example', (provider, example) => {
    renderSection(provider, null)
    expect(screen.getByLabelText(i18n.t('settingsPage.geocoding.urlLabel'))).toHaveAttribute('placeholder', example)
  })

  const address = 'https://places.example.org/reverse'
  const saved = () => ({ type: 'success', title: i18n.t('settingsPage.geocoding.saved') })

  it.each(['nominatim', 'off'])('names the address the server removed when switching to %s', next => {
    renderSection('photon', address)
    expect(chooseProvider(next, null)).toEqual([{ geocode_fallback_provider: next }])
    const message = i18n.t('settingsPage.geocoding.urlRemoved', { url: address })
    expect(message).toContain(address)
    expect(enrichment.addToast).toHaveBeenCalledWith({ ...saved(), message })
  })

  it('says nothing about an address the server kept', () => {
    renderSection('off', address)
    chooseProvider('photon', address)
    expect(enrichment.addToast).toHaveBeenCalledWith(saved())
  })
})
