import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import WorkshopPage from './WorkshopPage'

const mocks = vi.hoisted(() => ({
  isAdmin: true,
  capabilities: {
    features: {
      document_ml: { configured: false, available: false, reason: 'core_profile' },
      geo_poi_enrichment: { configured: false, available: false, reason: 'core_profile' },
    },
  } as Record<string, unknown>,
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.capabilities }),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ isAdmin: mocks.isAdmin }),
}))

function renderWorkshop() {
  return render(
    <MemoryRouter>
      <WorkshopPage />
    </MemoryRouter>,
  )
}

describe('WorkshopPage deployment capabilities', () => {
  beforeEach(() => {
    mocks.isAdmin = true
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
    expect(screen.getByText('Zu prüfen')).toBeInTheDocument()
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

  it('hides the bulk reprocess entry for non-admins', () => {
    mocks.isAdmin = false

    renderWorkshop()

    expect(screen.queryByText('Neu verarbeiten')).not.toBeInTheDocument()
    expect(screen.getByText('Ausrüstung')).toBeInTheDocument()
  })
})
