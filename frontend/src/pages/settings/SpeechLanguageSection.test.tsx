import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it, vi } from 'vitest'
import { DictationContext, type DictationContextValue } from '@/components/dictation/dictationContext'
import { SpeechLanguageSection } from './SpeechLanguageSection'

const mocks = vi.hoisted(() => ({ apiClient: vi.fn(), addToast: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: mocks.apiClient }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast }) }))
vi.mock('@/providers/UserProvider', () => ({ useCurrentUserId: () => 'anna' }))

let stored: unknown
let fails: boolean
beforeEach(() => {
  vi.clearAllMocks()
  stored = undefined
  fails = false
  mocks.apiClient.mockImplementation(async (_path: string, options?: { body: unknown }) => {
    if (!options) return { speech_language: stored }
    if (fails) throw new Error('offline')
    stored = options.body
  })
})

function show(availability: DictationContextValue['availability'] = 'ready') {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <DictationContext value={{ availability } as DictationContextValue}>
        <SpeechLanguageSection />
      </DictationContext>
    </QueryClientProvider>,
  )
}
const select = () => screen.findByRole<HTMLSelectElement>('combobox', { name: 'Sprache' })

it.each([
  [undefined, 'interface'],
  ['it', 'it'],
  ['xx', 'interface'],
  [7, 'interface'],
])('reads %j as %s', async (value, choice) => {
  stored = value
  show()
  const field = await select()
  await waitFor(() => expect(field).toBeEnabled())
  expect(field).toHaveValue(choice)
})

it('stores the choice and warns about the automatic one', async () => {
  show()
  const field = await select()
  await waitFor(() => expect(field).toBeEnabled())
  await userEvent.selectOptions(field, 'Automatisch erkennen')
  await waitFor(() => expect(field).toHaveValue('auto'))
  expect(mocks.apiClient).toHaveBeenCalledWith('/settings/ml/user/speech_language', { method: 'PUT', body: 'auto' })
  expect(field).toHaveAccessibleDescription('Bei kurzen Abschnitten kann Skadia die Sprache verwechseln.')
})

it('says so when the choice was not stored', async () => {
  show()
  const field = await select()
  await waitFor(() => expect(field).toBeEnabled())
  fails = true
  await userEvent.selectOptions(field, 'Italiano')
  await waitFor(() => expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
  expect(field).toHaveValue('interface')
})

it('is not there without dictation', () => {
  show('hidden')
  expect(screen.queryByRole('combobox')).toBeNull()
})
