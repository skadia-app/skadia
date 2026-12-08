import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { GeoDefaults } from '@/api/geodata'
import DerivedSettingsEditor from './DerivedSettingsEditor'
import { defaultsWithPolicy } from './geodataTestData'

const mocks = vi.hoisted(() => ({ put: vi.fn(), addToast: vi.fn() }))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  putGeodataDefaults: mocks.put,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

function renderEditor(defaults: GeoDefaults | undefined) {
  return render(<DerivedSettingsEditor defaults={defaults} />, { wrapper })
}

function optionNames(select: HTMLElement) {
  return within(select)
    .getAllByRole('option')
    .map(o => o.textContent)
}

describe('DerivedSettingsEditor', () => {
  beforeEach(() => {
    mocks.put.mockReset()
    mocks.put.mockImplementation(async (u: object) => ({ ...defaultsWithPolicy(), ...u }))
    mocks.addToast.mockReset()
  })

  it('offers only the values the server offers', () => {
    renderEditor(defaultsWithPolicy())
    expect(optionNames(screen.getByLabelText('Abgeleitete Daten neu bauen'))).toEqual(['Nur von Hand', 'Monatlich'])
    expect(optionNames(screen.getByLabelText('Routing-Segmente'))).toEqual(['Herunterladen'])
    expect(screen.getByLabelText('Abgeleitete Daten neu bauen')).toHaveValue('manual')
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it('shows a stored value the server no longer offers as marked and not selectable', () => {
    renderEditor(defaultsWithPolicy({ derived_rebuild: 'with_updates' }))
    const select = screen.getByLabelText('Abgeleitete Daten neu bauen')
    expect(select).toHaveValue('with_updates')
    const stale = within(select).getByRole('option', {
      name: 'Mit jedem Update der Kartendaten (wird nicht mehr angeboten)',
    })
    expect(stale).toBeDisabled()
  })

  it('saves only the changed setting', async () => {
    renderEditor(defaultsWithPolicy())
    await userEvent.selectOptions(screen.getByLabelText('Abgeleitete Daten neu bauen'), 'monthly')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.put).toHaveBeenCalled())
    expect(mocks.put.mock.calls[0][0]).toEqual({ derived_rebuild: 'monthly' })
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'success', title: 'Einstellungen für abgeleitete Daten gespeichert' }),
    )
  })

  it('warns before switching the segments to building them here', async () => {
    renderEditor(defaultsWithPolicy({ offered: { derived_rebuild: ['manual'], brouter_mode: ['download', 'build'] } }))
    expect(screen.queryByText(/Heruntergeladene Segmente werden/)).not.toBeInTheDocument()
    await userEvent.selectOptions(screen.getByLabelText('Routing-Segmente'), 'build')
    expect(screen.getByText(/Heruntergeladene Segmente werden durch hier gebaute ersetzt/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(mocks.put).toHaveBeenCalled())
    expect(mocks.put.mock.calls[0][0]).toEqual({ brouter_mode: 'build' })
  })

  it('shows nothing when the server reports no offered values', () => {
    const { container } = renderEditor({ features: ['osm_data'], auto_update: true })
    expect(container).toBeEmptyDOMElement()
  })
})
