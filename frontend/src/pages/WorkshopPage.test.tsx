import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchActivities } from '@/api/activities'
import WorkshopPage from './WorkshopPage'

const mocks = vi.hoisted(() => ({
  isAdmin: false,
  capabilities: {
    features: {
      document_ml: { configured: false, available: false, reason: 'core_profile' },
      geo_poi_enrichment: { configured: false, available: false, reason: 'core_profile' },
    },
  } as Record<string, unknown>,
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ isAdmin: mocks.isAdmin }),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.capabilities }),
}))

vi.mock('@/api/activities', () => ({
  fetchActivities: vi.fn(),
}))

function renderWorkshop() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <WorkshopPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const openValueReviews = (total: number) =>
  vi.mocked(fetchActivities).mockResolvedValue({ activities: [], next_cursor: null, total })

describe('WorkshopPage deployment capabilities', () => {
  beforeEach(() => {
    mocks.isAdmin = false
    openValueReviews(0)
    mocks.capabilities = {
      features: {
        document_ml: { configured: false, available: false, reason: 'core_profile' },
        geo_poi_enrichment: { configured: false, available: false, reason: 'core_profile' },
      },
    }
  })

  it('keeps core-safe tiles, disables document review, and hides unconfigured summit collection in Core', () => {
    renderWorkshop()

    expect(screen.getByText('Physiologisches Profil')).toBeInTheDocument()
    expect(screen.getByText('Ausrüstung')).toBeInTheDocument()
    expect(screen.getByText('Neu verarbeiten')).toBeInTheDocument()
    expect(screen.getByText('Fusionskandidaten')).toBeInTheDocument()
    expect(screen.getByText('Ungeklärte Importe')).toBeInTheDocument()
    expect(screen.queryByText('Zu prüfen')).not.toBeInTheDocument()
    expect(screen.getByText('Dokument-Überprüfung').closest('[aria-disabled="true"]')).not.toBeNull()
    expect(screen.queryByText('Gipfelsammlung')).not.toBeInTheDocument()
  })

  it('does not show the analytics summit collection in workshop when geodata is configured but unavailable', () => {
    mocks.capabilities = {
      features: {
        document_ml: { configured: false, available: false, reason: 'core_profile' },
        geo_poi_enrichment: { configured: true, available: false, reason: 'missing_artifacts' },
      },
    }

    renderWorkshop()

    expect(screen.queryByText('Gipfelsammlung')).not.toBeInTheDocument()
  })

  it('shows document review when document capabilities are available', () => {
    mocks.capabilities = {
      features: {
        document_ml: { configured: true, available: true },
        geo_poi_enrichment: { configured: true, available: true },
      },
    }

    renderWorkshop()

    expect(screen.getByRole('link', { name: /Dokument-Überprüfung/i })).toBeInTheDocument()
    expect(screen.queryByText('Gipfelsammlung')).not.toBeInTheDocument()
  })

  it('shows the reprocess and scheduled tasks entries to every user', () => {
    renderWorkshop()

    expect(screen.getByRole('link', { name: /Neu verarbeiten/ })).toHaveAttribute('href', '/workshop/reprocess')
    expect(screen.getByRole('link', { name: /Geplante Aufgaben/ })).toHaveAttribute('href', '/workshop/tasks')
    expect(screen.getByRole('link', { name: /Einstellungen/ })).toHaveAttribute('href', '/settings')
    expect(screen.queryByRole('link', { name: /Administration/ })).not.toBeInTheDocument()
  })

  it('shows the administration card only for admins', () => {
    mocks.isAdmin = true
    renderWorkshop()

    expect(screen.getByRole('link', { name: /Administration/ })).toHaveAttribute('href', '/settings?tab=admin')
  })

  it('links the device values card to the reprocess page with the value check selected', async () => {
    openValueReviews(0)
    renderWorkshop()

    const card = screen.getByRole('link', { name: /Gerätewerte/ })
    expect(card).toHaveAttribute('href', '/workshop/reprocess?scope=value_check')
    expect(card).toHaveTextContent('Distanz, Höhenmeter und Bewegungszeit prüfen und korrigieren')
    expect(await screen.findByText('Keine offenen Hinweise')).toBeInTheDocument()
  })

  it('counts the activities with open value hints on the device values card', async () => {
    openValueReviews(12)
    renderWorkshop()

    expect(await screen.findByText('12 offene Hinweise')).toBeInTheDocument()
    expect(fetchActivities).toHaveBeenCalledWith(undefined, 1, undefined, undefined, { valueReview: 'open' })
  })

  it('uses the singular for one open hint and shows no count while it loads', async () => {
    openValueReviews(1)
    renderWorkshop()

    expect(screen.queryByText(/offene?r? Hinweise?$/)).not.toBeInTheDocument()
    expect(await screen.findByText('1 offener Hinweis')).toBeInTheDocument()
  })
})
