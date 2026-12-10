import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { GeosearchOnlineSection } from './SettingsPage'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({
  settings: {} as Record<string, unknown>,
  mutate: vi.fn(),
}))

vi.mock('@/lib/useEnrichmentSettings', () => ({
  useEnrichmentSettings: () => ({
    settings: mocks.settings,
    isLoading: false,
    isError: false,
    mutation: { mutate: mocks.mutate, isPending: false },
  }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: vi.fn() }),
}))

describe('GeosearchOnlineSection', () => {
  beforeEach(async () => {
    mocks.mutate.mockReset()
    await i18n.changeLanguage('en')
  })

  it('saves the switch as a partial update and names the host', () => {
    mocks.settings = {
      geosearch_online_enabled: false,
      geosearch_online_available: true,
      geosearch_online_host: 'search.example.org',
    }
    render(<GeosearchOnlineSection />)
    expect(screen.getByRole('note')).toHaveTextContent('search.example.org')
    fireEvent.click(screen.getByRole('checkbox', { name: 'Use online search' }))
    expect(mocks.mutate).toHaveBeenCalledWith({ geosearch_online_enabled: true }, expect.anything())
  })

  it('is greyed out when the instance turned online search off', () => {
    mocks.settings = { geosearch_online_enabled: true, geosearch_online_available: false }
    render(<GeosearchOnlineSection />)
    const box = screen.getByRole('checkbox', { name: 'Use online search' })
    expect(box).toBeDisabled()
    expect(box).not.toBeChecked()
    expect(screen.getByText('Online search is turned off on this instance.')).toBeInTheDocument()
    expect(screen.queryByRole('note')).not.toBeInTheDocument()
  })
})
