import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { createBloodPressure, createRestingHeartRate, createWeightEntry } from '@/api/healthMutations'
import { getUserProfile } from '@/api/settings'
import type { UserProfile } from '@/api/types'
import { ToastContainer } from '@/components/Toast'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import HealthEntryDialog from './HealthEntryDialog'

const userPrefs = vi.hoisted(() => ({ locale: 'de', units: 'metric' as 'metric' | 'imperial' }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => userPrefs }))
vi.mock('@/api/healthMutations', () => ({
  createWeightEntry: vi.fn(async () => ({})),
  createBloodPressure: vi.fn(async () => ({})),
  createRestingHeartRate: vi.fn(async () => ({})),
}))

vi.mock('@/api/settings', () => ({ getUserProfile: vi.fn() }))

const loadProfile = vi.mocked(getUserProfile)
const profileWithHeight = (height_cm: number | null): UserProfile => ({ gender: '', effective_max_hr: 190, height_cm })
const saveWeight = vi.mocked(createWeightEntry)
const savePressure = vi.mocked(createBloodPressure)
const savePulse = vi.mocked(createRestingHeartRate)
const conflict = () => new ApiError(409, 'Conflict')

function open() {
  const onClose = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <HealthEntryDialog onClose={onClose} />
        <ToastContainer />
      </ToastProvider>
    </QueryClientProvider>,
  )
  return onClose
}

describe('HealthEntryDialog', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    userPrefs.units = 'metric'
    loadProfile.mockResolvedValue(profileWithHeight(null))
    await i18n.changeLanguage('de')
  })

  it('stores a weight typed right after opening with Enter, measured now', async () => {
    const onClose = open()
    expect(screen.getByLabelText('Gewicht')).toHaveFocus()
    const before = Date.now()
    await userEvent.keyboard('82,4{Enter}')
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
    expect(saveWeight).toHaveBeenCalledOnce()
    const input = saveWeight.mock.calls[0][0]
    expect(input).toMatchObject({ weight_g: 82_400, override: false })
    expect(Date.parse(input.measured_at_utc)).toBeGreaterThanOrEqual(before)
    expect(Date.parse(input.measured_at_utc)).toBeLessThanOrEqual(Date.now())
    expect(savePressure).not.toHaveBeenCalled()
    expect(savePulse).not.toHaveBeenCalled()
  })

  it('stores all entered values at the chosen time', async () => {
    const onClose = open()
    await userEvent.type(screen.getByLabelText('Gewicht'), '70')
    await userEvent.type(screen.getByLabelText('Körperfett'), '18.5')
    await userEvent.type(screen.getByLabelText('Systolisch'), '121')
    await userEvent.type(screen.getByLabelText('Diastolisch'), '79')
    await userEvent.type(screen.getByLabelText('Ruhepuls'), '48')
    await userEvent.click(screen.getByRole('button', { name: 'Ändern' }))
    fireEvent.change(screen.getByLabelText('Zeitpunkt'), { target: { value: '2026-01-02T07:30' } })
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
    const at = new Date('2026-01-02T07:30').toISOString()
    expect(saveWeight.mock.calls[0][0]).toMatchObject({ measured_at_utc: at, weight_g: 70_000, body_fat_pct: 18.5 })
    expect(savePressure.mock.calls[0][0]).toMatchObject({ measured_at: at, systolic: 121, diastolic: 79 })
    expect(savePulse.mock.calls[0][0]).toMatchObject({ measured_at: at, resting_heart_rate: 48 })
  })

  it('reads pounds and stores grams', async () => {
    userPrefs.units = 'imperial'
    open()
    await userEvent.keyboard('154.3{Enter}')
    await waitFor(() => expect(saveWeight).toHaveBeenCalled())
    expect(saveWeight.mock.calls[0][0].weight_g).toBe(69_989)
  })

  it.each([
    ['metric', 'de', '72,5', 180, 'BMI 22,4'],
    ['imperial', 'en', '160', 180, 'BMI 22.4'],
    ['metric', 'fr', '81', 180, 'IMC 25,0'],
    // Exactly 20.15: the API rounds it up.
    ['metric', 'de', '80,6', 200, 'BMI 20,2'],
  ] as const)('shows the BMI of the entered weight (%s, %s, %s)', async (units, locale, weight, height, expected) => {
    userPrefs.units = units
    userPrefs.locale = locale
    try {
      await i18n.changeLanguage(locale)
      loadProfile.mockResolvedValue(profileWithHeight(height))
      open()
      await userEvent.keyboard(weight)
      expect(await screen.findByText(expected)).toBeInTheDocument()
      const weightField = screen.getAllByRole('textbox')[0]
      expect(weightField).toHaveAccessibleDescription(expected)
      for (const noWeight of ['x', '7000', '']) {
        fireEvent.change(weightField, { target: { value: noWeight } })
        expect(screen.queryByText(/BMI|IMC/)).not.toBeInTheDocument()
        fireEvent.change(weightField, { target: { value: weight } })
        expect(screen.getByText(expected)).toBeInTheDocument()
      }
    } finally {
      userPrefs.locale = 'de'
    }
  })

  it.each([
    ['no height is stored', () => loadProfile.mockResolvedValue(profileWithHeight(null))],
    ['the profile cannot be loaded', () => loadProfile.mockRejectedValue(new ApiError(500, 'Error'))],
  ])('shows no BMI and still saves when %s', async (_, prepare) => {
    prepare()
    const onClose = open()
    await userEvent.keyboard('72,5')
    await waitFor(() => expect(loadProfile).toHaveBeenCalled())
    expect(screen.queryByText(/BMI/)).not.toBeInTheDocument()
    await userEvent.keyboard('{Enter}')
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
  })

  it.each([
    ['nothing entered', [], 'Trag mindestens einen Wert ein'],
    ['no number', [['Gewicht', 'abc']], '0,1 bis 699 kg'],
    ['a value out of range', [['Ruhepuls', '300']], '20 bis 250 bpm'],
    ['a fraction of a beat', [['Ruhepuls', '48,5']], '20 bis 250 bpm'],
    ['body fat without a weight', [['Körperfett', '18']], 'Dazu gehört ein Gewicht'],
    ['half a blood pressure', [['Systolisch', '120']], 'Bitte beide Blutdruckwerte eintragen'],
  ])('refuses %s', async (_, entered, message) => {
    const onClose = open()
    for (const [label, value] of entered) await userEvent.type(screen.getByLabelText(label), value)
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(screen.getByText(message)).toBeInTheDocument()
    expect(saveWeight).not.toHaveBeenCalled()
    expect(savePressure).not.toHaveBeenCalled()
    expect(savePulse).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('keeps the time field while a part of it is missing', async () => {
    open()
    await userEvent.type(screen.getByLabelText('Gewicht'), '70')
    await userEvent.click(screen.getByRole('button', { name: 'Ändern' }))
    // The browser reports an empty value, for example after the first digit of a day.
    fireEvent.change(screen.getByLabelText('Zeitpunkt'), { target: { value: '' } })
    expect(screen.getByLabelText('Zeitpunkt')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(screen.getByRole('alert')).toHaveTextContent('gültiges Datum')

    fireEvent.change(screen.getByLabelText('Zeitpunkt'), { target: { value: '0026-01-02T07:30' } })
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(screen.getByRole('alert')).toHaveTextContent('gültiges Datum')
    expect(saveWeight).not.toHaveBeenCalled()

    await userEvent.click(screen.getByRole('button', { name: 'Jetzt verwenden' }))
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(saveWeight).toHaveBeenCalledOnce())
  })

  it('stays open until a running save has a result', async () => {
    let reject: (reason: Error) => void = () => {}
    savePulse.mockImplementationOnce(() => new Promise((_, r) => (reject = r)))
    const onClose = open()
    await userEvent.type(screen.getByLabelText('Ruhepuls'), '48{Enter}')
    await userEvent.keyboard('9{Escape}')
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByLabelText('Ruhepuls')).toHaveValue('48')
    reject(conflict())
    expect(await screen.findByText(/andere Werte: Ruhepuls\./)).toBeInTheDocument()
  })

  it('fails at once without a connection and keeps the values', async () => {
    onlineManager.setOnline(false)
    try {
      saveWeight.mockRejectedValueOnce(new TypeError('Failed to fetch'))
      const onClose = open()
      await userEvent.keyboard('82,4{Enter}')
      expect(await screen.findByText('Nicht gespeichert: Gewicht')).toBeInTheDocument()
      expect(screen.getByLabelText('Gewicht')).toHaveValue('82,4')
      await userEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
      expect(onClose).toHaveBeenCalledOnce()
    } finally {
      onlineManager.setOnline(true)
    }
  })

  it('names the time when the server refuses it', async () => {
    saveWeight.mockRejectedValueOnce(new ApiError(400, 'Bad Request'))
    open()
    await userEvent.keyboard('82,4{Enter}')
    expect(await screen.findByText(/Zeitpunkt nicht angenommen/)).toBeInTheDocument()
  })

  it('marks an incomplete time and keeps the limit of the field while typing', async () => {
    open()
    await userEvent.type(screen.getByLabelText('Gewicht'), '70')
    await userEvent.click(screen.getByRole('button', { name: 'Ändern' }))
    const field = screen.getByLabelText('Zeitpunkt')
    const limit = field.getAttribute('max')
    const clock = vi.spyOn(Date, 'now').mockReturnValue(Date.now() + 120_000)
    fireEvent.change(field, { target: { value: '' } })
    expect(field).toHaveAttribute('max', limit)
    clock.mockRestore()
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(field).toHaveAccessibleDescription(/gültiges Datum/)
    expect(field).toBeInvalid()
    await waitFor(() => expect(field).toHaveFocus())
  })

  it('refuses a time in the future', async () => {
    open()
    await userEvent.type(screen.getByLabelText('Gewicht'), '70')
    await userEvent.click(screen.getByRole('button', { name: 'Ändern' }))
    fireEvent.change(screen.getByLabelText('Zeitpunkt'), { target: { value: '2999-01-01T00:00' } })
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(screen.getByRole('alert')).toHaveTextContent('Der Zeitpunkt liegt in der Zukunft')
    expect(saveWeight).not.toHaveBeenCalled()
  })

  it('asks before it replaces values and repeats only those', async () => {
    savePulse.mockRejectedValueOnce(conflict()).mockRejectedValueOnce(conflict())
    const onClose = open()
    await userEvent.type(screen.getByLabelText('Gewicht'), '70')
    await userEvent.type(screen.getByLabelText('Ruhepuls'), '48')
    await userEvent.keyboard('{Enter}')
    expect(await screen.findByText(/andere Werte: Ruhepuls\./)).toBeInTheDocument()
    expect(screen.getByText('Gespeichert: Gewicht')).toBeInTheDocument()

    // Not replaced: the stored weight is gone from the form, the pulse stays.
    await userEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
    expect(screen.getByLabelText('Gewicht')).toHaveValue('')
    expect(screen.getByLabelText('Ruhepuls')).toHaveValue('48')
    expect(onClose).not.toHaveBeenCalled()

    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Werte ersetzen' }))
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
    expect(saveWeight).toHaveBeenCalledOnce()
    expect(savePulse).toHaveBeenCalledTimes(3)
    expect(savePulse.mock.calls[2][0]).toEqual({ ...savePulse.mock.calls[1][0], override: true })
  })

  it('keeps the values that could not be stored', async () => {
    savePressure.mockRejectedValueOnce(new ApiError(500, 'unavailable'))
    const onClose = open()
    await userEvent.type(screen.getByLabelText('Gewicht'), '70')
    await userEvent.type(screen.getByLabelText('Systolisch'), '120')
    await userEvent.type(screen.getByLabelText('Diastolisch'), '80')
    await userEvent.keyboard('{Enter}')
    await waitFor(() => expect(screen.getByLabelText('Gewicht')).toHaveValue(''))
    expect(screen.getByLabelText('Systolisch')).toHaveValue('120')
    expect(onClose).not.toHaveBeenCalled()
  })
})
