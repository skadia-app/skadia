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
  const answers: Array<(error?: Error) => void> = []
  mocks.updateWeatherSettings.mockImplementation(
    (prefs: WeatherPrefs) =>
      new Promise((resolve, reject) => answers.push(error => (error ? reject(error) : resolve(prefs)))),
  )
  return answers
}

const autoTags = () => screen.findByRole('switch', { name: 'Automatic weather tags' })
const minutes = () => screen.getByLabelText('Two readings from tour duration')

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

  it('goes on from the change on its way when the page is opened again', async () => {
    const answers = holdSaves()
    const first = renderWeatherSettings(new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } }))
    fireEvent.click(await autoTags())
    first.unmount()

    renderWeatherSettings(first.client)
    expect(await autoTags()).not.toBeChecked()
    fireEvent.change(minutes(), { target: { value: '90' } })
    await delayOver()
    await act(async () => answers[0]())

    await waitFor(() => expect(answers).toHaveLength(2))
    expect(mocks.updateWeatherSettings.mock.calls[1][0]).toEqual({
      ...stored,
      auto_tags: false,
      long_duration_s: 5400,
    })
  })

  it.each(['succeeds', 'fails'] as const)('keeps newer edits across remounts when an older save %s', async outcome => {
    const answers = holdSaves()
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    const first = renderWeatherSettings(client)
    fireEvent.click(await autoTags())
    first.unmount()
    await waitFor(() => expect(answers).toHaveLength(1))

    const second = renderWeatherSettings(client)
    expect(await autoTags()).not.toBeChecked()
    fireEvent.change(minutes(), { target: { value: '90' } })
    // The full second edit is queued while the first save remains open.
    second.unmount()
    await act(async () => answers[0](outcome === 'fails' ? new Error('offline') : undefined))
    await waitFor(() => expect(answers).toHaveLength(2))

    const third = renderWeatherSettings(client)
    expect(await autoTags()).not.toBeChecked()
    expect(minutes()).toHaveValue(90)
    expect(mocks.getWeatherSettings).toHaveBeenCalledTimes(1)
    fireEvent.change(screen.getByLabelText('Mountain/valley weather from elevation difference'), {
      target: { value: '600' },
    })
    third.unmount()
    await act(async () => answers[1]())
    await waitFor(() => expect(answers).toHaveLength(3))
    expect(mocks.updateWeatherSettings.mock.calls[2][0]).toEqual({
      ...stored,
      auto_tags: false,
      long_duration_s: 5400,
      mountain_threshold_m: 600,
    })
    await act(async () => answers[2]())
  })

  it('shows the stored value again when a change sent while leaving fails', async () => {
    mocks.updateWeatherSettings.mockRejectedValue(new Error('offline'))
    const first = renderWeatherSettings(new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } }))
    fireEvent.click(await autoTags())
    await act(async () => first.unmount())

    renderWeatherSettings(first.client)

    await waitFor(async () => expect(await autoTags()).toBeChecked())
  })

  it('keeps a newer change when an earlier save is answered', async () => {
    const answers = holdSaves()
    renderWeatherSettings()
    fireEvent.click(await autoTags())
    await waitFor(() => expect(answers).toHaveLength(1), { timeout: 1500 })

    fireEvent.change(minutes(), { target: { value: '90' } })
    await act(async () => answers[0]())

    expect(minutes()).toHaveValue(90)
    await waitFor(() => expect(answers).toHaveLength(2), { timeout: 1500 })
    expect(mocks.updateWeatherSettings.mock.calls[1][0]).toEqual({
      ...stored,
      auto_tags: false,
      long_duration_s: 5400,
    })
  })

  it('keeps the newest change on screen and on the server when answers could cross', async () => {
    let server = stored
    const open: Array<() => void> = []
    mocks.updateWeatherSettings.mockImplementation(
      (prefs: WeatherPrefs) =>
        new Promise(resolve =>
          open.push(() => {
            server = prefs
            resolve(prefs)
          }),
        ),
    )
    const answerNewestFirst = async () => {
      while (open.length) await act(async () => open.pop()!())
    }
    renderWeatherSettings()
    fireEvent.click(await autoTags())
    await delayOver()
    fireEvent.change(minutes(), { target: { value: '90' } })
    await delayOver()

    await answerNewestFirst()
    await waitFor(() => expect(mocks.updateWeatherSettings).toHaveBeenCalledTimes(2))
    await answerNewestFirst()

    expect(server).toEqual({ ...stored, auto_tags: false, long_duration_s: 5400 })
    expect(minutes()).toHaveValue(90)
  })

  it('sends the change made while leaving after the one still on its way', async () => {
    const answers = holdSaves()
    const view = renderWeatherSettings()
    fireEvent.click(await autoTags())
    await delayOver()
    fireEvent.change(minutes(), { target: { value: '90' } })
    view.unmount()

    await act(async () => answers[0]())

    await waitFor(() => expect(answers).toHaveLength(2))
    expect(mocks.updateWeatherSettings.mock.calls[1][0].long_duration_s).toBe(5400)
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

  it('does not send a queued change once another account has taken over', async () => {
    const answers = holdSaves()
    renderWeatherSettings()
    fireEvent.click(await autoTags())
    await delayOver()
    fireEvent.change(minutes(), { target: { value: '90' } })
    await delayOver()

    act(() => resetAuthSession())
    await act(async () => answers[0]())
    await delayOver()

    expect(mocks.updateWeatherSettings).toHaveBeenCalledTimes(1)
  })
})
