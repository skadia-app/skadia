import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from '@/i18n/I18nProvider'

const { setLocaleMock, setUnitsMock, setCurrencyMock, setTimezoneMock, addToastMock, state } = vi.hoisted(() => ({
  setLocaleMock: vi.fn(),
  setUnitsMock: vi.fn(),
  setCurrencyMock: vi.fn(),
  setTimezoneMock: vi.fn(),
  addToastMock: vi.fn(),
  state: { timezone: 'UTC', browser: 'Europe/Berlin', currency: null as string | null },
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({
    user: { currency: state.currency },
    locale: 'en',
    units: 'metric',
    timezone: state.timezone,
    setLocale: setLocaleMock,
    setUnits: setUnitsMock,
    setCurrency: setCurrencyMock,
    setTimezone: setTimezoneMock,
  }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: addToastMock }),
}))

vi.mock('@/lib/taskSchedule', async () => {
  const actual = await vi.importActual<typeof import('@/lib/taskSchedule')>('@/lib/taskSchedule')
  return {
    ...actual,
    browserTimeZone: () => state.browser,
    supportedTimeZones: () => ['UTC', 'America/New_York', 'Europe/Berlin'],
  }
})

import PreferencesSection from './PreferencesSection'

function renderSection() {
  return render(
    <I18nProvider>
      <PreferencesSection />
    </I18nProvider>,
  )
}

describe('PreferencesSection timezone selector', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    state.timezone = 'UTC'
    state.browser = 'Europe/Berlin'
    setTimezoneMock.mockResolvedValue(undefined)
  })

  it('saves a newly selected timezone', async () => {
    renderSection()

    const select = screen.getByLabelText(/Zeitzone|Time zone/)
    expect(select).toHaveValue('UTC')

    // Browsing the list, also by keyboard, must not store every zone on the way.
    await userEvent.selectOptions(select, 'Europe/Berlin')
    await userEvent.selectOptions(select, 'America/New_York')
    expect(setTimezoneMock).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: /^(Zeitzone speichern|Save time zone)$/ }))

    await waitFor(() => {
      expect(setTimezoneMock).toHaveBeenCalledWith('America/New_York')
    })
    expect(addToastMock).toHaveBeenCalledWith(expect.objectContaining({ type: 'success' }))
  })

  it('enables saving only for another timezone', async () => {
    renderSection()
    const save = screen.getByRole('button', { name: /^(Zeitzone speichern|Save time zone)$/ })
    expect(save).toBeDisabled()
    await userEvent.selectOptions(screen.getByLabelText(/Zeitzone|Time zone/), 'Europe/Berlin')
    expect(save).toBeEnabled()
  })

  it('keeps a timezone selected while another one is being saved', async () => {
    let finish = () => {}
    setTimezoneMock.mockReturnValueOnce(
      new Promise<void>(resolve => {
        finish = resolve
      }),
    )
    renderSection()
    const select = screen.getByLabelText(/Zeitzone|Time zone/)
    await userEvent.selectOptions(select, 'Europe/Berlin')
    await userEvent.click(screen.getByRole('button', { name: /^(Zeitzone speichern|Save time zone)$/ }))
    await userEvent.selectOptions(select, 'America/New_York')
    finish()
    await waitFor(() => expect(addToastMock).toHaveBeenCalled())
    expect(select).toHaveValue('America/New_York')
  })

  it('offers a quick button to adopt the browser timezone when it differs', async () => {
    renderSection()

    const btn = screen.getByRole('button', { name: /Europe\/Berlin/ })
    await userEvent.click(btn)

    await waitFor(() => {
      expect(setTimezoneMock).toHaveBeenCalledWith('Europe/Berlin')
    })
  })

  it('replaces an unsaved selection when the browser timezone is adopted', async () => {
    setTimezoneMock.mockImplementation(async (zone: string) => {
      state.timezone = zone
    })
    renderSection()
    const select = screen.getByLabelText(/Zeitzone|Time zone/)
    await userEvent.selectOptions(select, 'America/New_York')
    await userEvent.click(screen.getByRole('button', { name: /Europe\/Berlin/ }))
    await waitFor(() => expect(addToastMock).toHaveBeenCalled())
    expect(select).toHaveValue('Europe/Berlin')
    expect(screen.getByRole('button', { name: /^(Zeitzone speichern|Save time zone)$/ })).toBeDisabled()
  })

  it('offers no browser timezone that is an alias of the stored one', () => {
    state.timezone = 'Asia/Kolkata'
    state.browser = 'Asia/Calcutta'
    renderSection()
    expect(screen.queryByRole('button', { name: /Asia/ })).not.toBeInTheDocument()
  })

  it('shows an error toast when saving the timezone fails', async () => {
    setTimezoneMock.mockRejectedValueOnce(new Error('invalid_timezone'))
    renderSection()

    const select = screen.getByLabelText(/Zeitzone|Time zone/)
    await userEvent.selectOptions(select, 'Europe/Berlin')
    await userEvent.click(screen.getByRole('button', { name: /^(Zeitzone speichern|Save time zone)$/ }))

    await waitFor(() => {
      expect(addToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          duration: 0,
        }),
      )
    })
  })
})

describe('PreferencesSection currency', () => {
  const none = /^(Keine Vorgabe, jedes Mal wählen|No default, choose every time)$/
  const choose = (name: RegExp) => {
    const field = screen.getByRole<HTMLInputElement>('combobox', { name: /^(Währung|Currency)$/ })
    fireEvent.focus(field)
    fireEvent.click(field)
    fireEvent.click(screen.getByRole('option', { name }))
  }

  beforeEach(() => {
    vi.clearAllMocks()
    state.currency = null
    setCurrencyMock.mockResolvedValue(undefined)
  })

  it('starts without a currency and stores a chosen one', async () => {
    renderSection()
    expect(screen.getByRole<HTMLInputElement>('combobox', { name: /^(Währung|Currency)$/ }).value).toMatch(none)
    choose(/\(CHF\)$/)
    await waitFor(() => expect(setCurrencyMock).toHaveBeenCalledWith('CHF'))
    expect(addToastMock).not.toHaveBeenCalled()
  })

  it('removes the stored currency', async () => {
    state.currency = 'CHF'
    renderSection()
    choose(none)
    await waitFor(() => expect(setCurrencyMock).toHaveBeenCalledWith(''))
  })

  it('shows an error toast when saving the currency fails', async () => {
    setCurrencyMock.mockRejectedValueOnce(new Error('invalid_currency'))
    renderSection()
    choose(/\(EUR\)$/)
    await waitFor(() =>
      expect(addToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: expect.stringMatching(/^(Nicht unterstützte Währung|Unsupported currency)\.$/),
        }),
      ),
    )
  })
})
