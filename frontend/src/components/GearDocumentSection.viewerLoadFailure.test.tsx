import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import GearDocumentSection from './GearDocumentSection'
import { downloadGearDocument, fetchGearDocuments } from '@/api/gear'
import type { GearDocument } from '@/api/types'
import { i18n } from '@/i18n/i18n'

// The viewer code is split off the page; this covers its chunk failing to load.
vi.mock('react-pdf', () => {
  throw new Error('Failed to fetch dynamically imported module')
})
vi.mock('@/providers/UserProvider', () => ({ useCurrentUserId: () => 'owner' }))
vi.mock('@/api/gear', () => ({
  fetchGearDocuments: vi.fn(),
  uploadGearDocument: vi.fn(),
  deleteGearDocument: vi.fn(),
  downloadGearDocument: vi.fn(),
}))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

URL.createObjectURL = vi.fn(() => 'blob:test')
URL.revokeObjectURL = vi.fn()

const receipt: GearDocument = {
  id: 'doc-1',
  gear_id: 'gear-1',
  component_id: null,
  service_event_id: null,
  doc_type: 'receipt',
  title: null,
  original_filename: 'receipt.pdf',
  content_type: 'application/pdf',
  file_size_bytes: 1024,
  file_hash: 'hash',
  processing_status: 'processed',
  created_at: '2026-05-11T00:00:00Z',
}

describe('GearDocumentSection preview when the viewer cannot be loaded', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
    vi.mocked(fetchGearDocuments).mockResolvedValue([receipt])
    vi.mocked(downloadGearDocument).mockResolvedValue(new Blob(['%PDF-1.4'], { type: 'application/pdf' }))
  })

  it('says the viewer could not be loaded instead of showing an unsupported file', async () => {
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <GearDocumentSection gearId="gear-1" />
      </QueryClientProvider>,
    )

    await user.click(await screen.findByText('receipt.pdf'))

    expect(await screen.findByRole('alert')).toHaveTextContent('Der PDF-Betrachter konnte nicht geladen werden')
    expect(screen.queryByText('Vorschau nicht verfügbar')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Löschen' })).toBeInTheDocument()
  })
})
