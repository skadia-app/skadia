import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { WeatherPrefs } from '@/api/types'
import { resetAuthSession } from '@/lib/authSession'
import { WeatherSettings } from './WeatherSettings'

const mocks = vi.hoisted(() => ({
  getWeatherSettings: vi.fn(),
  updateWeatherSettings: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

vi.mock('@/api/settings', () => ({
  getWeatherSettings: mocks.getWeatherSettings,
  updateWeatherSettings: mocks.updateWeatherSettings,
}))

vi.mock('@/api/client', () => ({
  apiClient: vi.fn(),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: vi.fn() }),
}))

const stored: WeatherPrefs = {
  reading_mode: 'auto',
  mountain_threshold_m: 500,
  long_duration_s: 7200,
  display_fields: ['temp_c'],
  auto_tags: true,
}

function renderWeatherSettings(client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  const view = render(
    <QueryClientProvider client={client}>
      <WeatherSettings />
    </QueryClientProvider>,
  )
  return { client, ...view }
}

/** Every save stays open until the test answers it. */
function holdSaves() {
  const answers: Array<() => void> = []
  mocks.updateWeatherSettings.mockImplementation(
    (prefs: WeatherPrefs) => new Promise(resolve => answers.push(() => resolve(prefs))),
  )
  return answers
}

const autoTags = () => screen.findByRole('switch', { name: 'Automatic weather tags' })

const delayOver = () => act(() => new Promise(resolve => setTimeout(resolve, 900)))

describe('WeatherSettings saving', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    mocks.getWeatherSettings.mockResolvedValue(stored)
    await i18n.changeLanguage('en')
  })

  it('saves a change that is still waiting when the page is left', async () => {
    const answers = holdSaves()
    const first = renderWeatherSettings()
    fireEvent.click(await autoTags())

    first.unmount()

    await waitFor(() => expect(answers).toHaveLength(1), { timeout: 200 })
    expect(mocks.updateWeatherSettings.mock.calls[0][0]).toEqual({ ...stored, auto_tags: false })

    // Coming back before the save is answered still ends with the saved value.
    renderWeatherSettings(first.client)
    await act(async () => answers[0]())
    await waitFor(async () => expect(await autoTags()).not.toBeChecked())
  })

  it('does not send a waiting change once another account has taken over', async () => {
    const answers = holdSaves()
    const view = renderWeatherSettings()
    fireEvent.click(await autoTags())

    act(() => resetAuthSession())
    view.unmount()
    await delayOver()

    expect(answers).toHaveLength(0)
  })
})
