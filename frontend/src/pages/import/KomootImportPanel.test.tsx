import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { KomootImportPanel } from './KomootImportPanel'

const komoot = vi.hoisted(() => ({
  komootLogin: vi.fn(),
  komootScan: vi.fn(),
  komootStartImport: vi.fn(),
  komootCredentialsStatus: vi.fn(),
  komootDeleteCredentials: vi.fn(),
  getKomootImportJob: vi.fn(),
}))
vi.mock('@/api/komoot', () => komoot)
vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key }) }))
vi.mock('@/hooks/useImportJobPolling', () => ({ useImportJobPolling: () => ({}) }))
vi.mock('./useImportJobLifecycle', () => ({ useImportJobCompletion: () => {}, useImportJobReconnect: () => {} }))

async function signIn() {
  komoot.komootCredentialsStatus.mockResolvedValue({ has_credentials: false, email: '' })
  komoot.komootLogin.mockResolvedValue({ status: 'ok' })
  komoot.komootDeleteCredentials.mockResolvedValue(undefined)
  const view = render(
    <QueryClientProvider client={new QueryClient()}>
      <KomootImportPanel />
    </QueryClientProvider>,
  )
  const input = (type: string) => view.container.querySelector(`input[type="${type}"]`) as HTMLInputElement
  fireEvent.change(input('email'), { target: { value: 'rider@example.invalid' } })
  fireEvent.change(input('password'), { target: { value: 'synthetic-password' } })
  fireEvent.click(screen.getByText('importsPage.komoot.loginAndScan'))
  return view
}

describe('sign-in without tour counts', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
    localStorage.clear()
  })

  it('searches again and shows what fails', async () => {
    komoot.komootScan.mockRejectedValue(new Error('failed to list tours'))
    await signIn()
    expect(await screen.findByText('failed to list tours')).toBeTruthy()
    expect(komoot.komootScan).toHaveBeenCalledOnce()
  })

  it('keeps the choice not to save the credentials', async () => {
    komoot.komootScan.mockResolvedValue({
      tour_count: 1,
      recorded_count: 1,
      planned_count: 0,
      new_count: 1,
      has_credentials: true,
    })
    const view = await signIn()
    await screen.findByText('importsPage.komoot.summary.newItems')
    view.unmount()
    // Credentials the account did not want stored are removed on leaving.
    expect(komoot.komootDeleteCredentials).toHaveBeenCalledOnce()
  })
})
