import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { fetchGearDocuments } from '@/api/gear'
import { i18n } from '@/i18n/i18n'
import GearDocumentSection from './GearDocumentSection'

vi.mock('@/providers/UserProvider', () => ({ useAccountCurrency: () => undefined, useCurrentUserId: () => 'owner' }))
vi.mock('@/api/gear', () => ({
  fetchGearDocuments: vi.fn(),
  uploadGearDocument: vi.fn(),
  deleteGearDocument: vi.fn(),
  downloadGearDocument: vi.fn(),
}))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

afterEach(() => vi.unstubAllEnvs())

it.each(['America/Los_Angeles', 'UTC', 'Asia/Tokyo'])('shows the day of a document unshifted in %s', async zone => {
  vi.stubEnv('TZ', zone)
  expect(Intl.DateTimeFormat().resolvedOptions().timeZone).toBe(zone)
  await i18n.changeLanguage('de')
  vi.mocked(fetchGearDocuments).mockResolvedValue([
    {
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
      document_date: '2026-03-02',
      created_at: '2026-05-11T00:00:00Z',
    },
  ])
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <GearDocumentSection gearId="gear-1" />
    </QueryClientProvider>,
  )
  expect(await screen.findByText('02.03.2026')).toBeInTheDocument()
})
