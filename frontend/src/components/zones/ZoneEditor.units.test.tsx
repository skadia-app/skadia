import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import type React from 'react'
import { describe, expect, it, vi } from 'vitest'
import { type EffectiveFtp, ZONE_TYPES, type SportZones, updateTrainingZones } from '@/api/trainingZones'
import { ToastProvider } from '@/lib/toast'
import ZoneEditorCard from './ZoneEditor'

vi.mock('@/api/trainingZones', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/trainingZones')>()),
  updateTrainingZones: vi.fn(async () => {}),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'imperial' }),
}))

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    i18n: { language: 'en' },
    t: (key: string, params?: Record<string, unknown>) => {
      const labels: Record<string, string> = {
        'gearZones.zoneEditor.saving': 'Saving...',
        'gearZones.zoneEditor.empty': 'No training zones',
        'gearZones.zoneEditor.source.deviceImport': 'Device import',
        'gearZones.zoneEditor.source.manual': 'Manual',
        'gearZones.zoneEditor.ftp.label': 'FTP used:',
        'gearZones.zoneEditor.ftp.zones.power': 'from the Power zones',
        'gearZones.zoneEditor.ftp.zones.hr': 'from the Heart Rate zones',
        'gearZones.zoneEditor.ftp.origin.profile': 'from your profile',
        'gearZones.zoneEditor.ftp.origin.default': 'estimate',
        'gearZones.zoneEditor.sections.heartRate.heading': 'Heart Rate zones',
        'gearZones.zoneEditor.sections.heartRate.thresholdPlaceholder': 'e.g. 165',
        'gearZones.zoneEditor.sections.heartRate.saveLabel': 'Save Heart Rate zones',
        'gearZones.zoneEditor.sections.heartRate.successTitle': 'Heart Rate zones saved',
        'gearZones.zoneEditor.sections.heartRate.errorTitle': 'Failed to save Heart Rate zones',
        'gearZones.zoneEditor.sections.power.heading': 'Power zones',
        'gearZones.zoneEditor.sections.power.thresholdPlaceholder': 'e.g. 280',
        'gearZones.zoneEditor.sections.power.saveLabel': 'Save Power zones',
        'gearZones.zoneEditor.sections.power.successTitle': 'Power zones saved',
        'gearZones.zoneEditor.sections.power.errorTitle': 'Failed to save Power zones',
        'gearZones.zoneEditor.sections.speed.heading': 'Speed zones',
        'gearZones.zoneEditor.sections.speed.thresholdPlaceholder': 'Optional',
        'gearZones.zoneEditor.sections.speed.saveLabel': 'Save Speed zones',
        'gearZones.zoneEditor.sections.speed.successTitle': 'Speed zones saved',
        'gearZones.zoneEditor.sections.speed.errorTitle': 'Failed to save Speed zones',
        'activityTables.zoneTable.name': 'Name',
        'activityTables.zoneTable.low': 'Low',
        'activityTables.zoneTable.high': 'High',
        'activityTables.zoneTable.max': 'max',
        'activityTables.zoneTable.add': '+ Add zone',
        'activityTables.zoneTable.removeTitle': 'Remove zone',
      }
      if (key === 'activityTables.zoneTable.defaultName') return `Zone ${params?.number}`
      if (key === 'activityTables.zoneTable.nameAria') return `Name for zone ${params?.number}`
      if (key === 'activityTables.zoneTable.upperBoundAria') return `Upper bound for zone ${params?.number}`
      if (key === 'activityTables.zoneTable.removeAria') return `Remove zone ${params?.number}`
      return labels[key] ?? key
    },
  }),
}))

describe('ZoneEditorCard unit preferences', () => {
  it('uses user units for speed zones while keeping heart-rate and power units fixed', () => {
    renderWithProviders(<ZoneEditorCard sportZones={sportZones()} />)

    expect(screen.getByText('LTHR (bpm)')).toBeInTheDocument()
    expect(screen.getByText('FTP (W)')).toBeInTheDocument()
    expect(screen.getByText('CSS (mph)')).toBeInTheDocument()
    const speedThreshold = screen.getByDisplayValue('22.4')
    expect(speedThreshold).toBeInTheDocument()
    expect(speedThreshold).toHaveAttribute('min', '0')
    expect(speedThreshold).toHaveAttribute('max', '62.1')
    expect(screen.queryByText('CSS (km/h)')).not.toBeInTheDocument()
  })
})

describe('ZoneEditorCard effective FTP', () => {
  const cases: [string, EffectiveFtp, string][] = [
    [
      'zones',
      { watts: 330, origin: 'zones', zone_type: 'hr', source_type: 'garmin_fit' },
      '330 W (from the Heart Rate zones · Device import)',
    ],
    [
      'own zones',
      { watts: 250, origin: 'zones', zone_type: 'power', source_type: 'manual_override' },
      '250 W (from the Power zones · Manual)',
    ],
    ['profile', { watts: 340, origin: 'profile' }, '340 W (from your profile)'],
    ['estimate', { watts: 200, origin: 'default' }, '200 W (estimate)'],
  ]
  it.each(cases)('names the origin: %s', (_name, effective_ftp, text) => {
    renderWithProviders(<ZoneEditorCard sportZones={{ ...sportZones(), effective_ftp }} />)
    expect(screen.getByText(/^FTP used:/)).toHaveTextContent(`FTP used: ${text}`)
  })

  it('shows the FTP of a sport without zones', () => {
    renderWithProviders(
      <ZoneEditorCard sportZones={{ ...sportZones(), zones: {}, effective_ftp: { watts: 340, origin: 'profile' } }} />,
    )
    expect(screen.getByText(/^FTP used:/)).toHaveTextContent('340 W')
    expect(screen.getByText('No training zones')).toBeInTheDocument()
  })

  it('says when a sub-sport uses the value of the sport', () => {
    const effective_ftp: EffectiveFtp = { watts: 250, origin: 'zones', zone_type: 'power', source_type: 'garmin_fit' }
    renderWithProviders(
      <ZoneEditorCard sportZones={{ ...sportZones(), sub_sport: 3, sub_type: 'trail', effective_ftp }} />,
    )
    expect(screen.getByText(/^FTP used:/)).toHaveTextContent('(from the Power zones · Running · Device import)')
  })
})

it('preserves a power draft while receiving updated profile and heart rate values', () => {
  const card = (watts: number, hr: number) => {
    const zones = { [ZONE_TYPES.HR]: { ...sportZones().zones[ZONE_TYPES.HR]!, threshold_heart_rate: hr } }
    return <ZoneEditorCard sportZones={{ ...sportZones(), zones, effective_ftp: { watts, origin: 'profile' } }} />
  }
  const view = renderWithProviders(card(340, 165))
  fireEvent.click(screen.getByRole('button', { name: 'gearZones.zoneEditor.addPower' }))
  fireEvent.change(screen.getByPlaceholderText('e.g. 280'), { target: { value: '360' } })
  view.rerender(card(350, 170))
  expect(screen.getByPlaceholderText('e.g. 280')).toHaveValue(360)
  expect(screen.getByPlaceholderText('e.g. 165')).toHaveValue(170)
  expect(screen.getByText(/^FTP used:/)).toHaveTextContent('350 W')
})

it('offers own power zones around the FTP in use', async () => {
  const zones = { [ZONE_TYPES.HR]: sportZones().zones[ZONE_TYPES.HR] }
  renderWithProviders(
    <ZoneEditorCard sportZones={{ ...sportZones(), zones, effective_ftp: { watts: 340, origin: 'profile' } }} />,
  )
  expect(screen.queryByText('Power zones')).not.toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'gearZones.zoneEditor.addPower' }))
  fireEvent.change(screen.getAllByDisplayValue('340')[0], { target: { value: '360' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save Power zones' }))
  await waitFor(() =>
    expect(updateTrainingZones).toHaveBeenCalledWith(
      expect.objectContaining({ zone_type: 'power', functional_threshold_power: 360, zone_highs: [360, 9999] }),
    ),
  )
})

it('does not offer power zones for a sport without an FTP', () => {
  renderWithProviders(<ZoneEditorCard sportZones={{ ...sportZones(), zones: {} }} />)
  expect(screen.queryByRole('button')).not.toBeInTheDocument()
})

it('saves the zones of a sub-sport for this sub-sport', async () => {
  renderWithProviders(<ZoneEditorCard sportZones={{ ...sportZones(), sub_sport: 3, sub_type: 'trail' }} />)
  fireEvent.click(screen.getByRole('button', { name: 'Save Power zones' }))
  await waitFor(() =>
    expect(updateTrainingZones).toHaveBeenCalledWith(
      expect.objectContaining({ sport: 1, sub_sport: 3, zone_type: 'power', functional_threshold_power: 280 }),
    ),
  )
})

it('does not save zones whose bounds are out of order', async () => {
  const zones = { [ZONE_TYPES.POWER]: sportZones().zones[ZONE_TYPES.POWER] }
  renderWithProviders(<ZoneEditorCard sportZones={{ ...sportZones(), zones }} />)
  const save = screen.getByRole('button', { name: 'Save Power zones' })
  const enter = (value: string) => {
    const bound = screen.getByLabelText('Upper bound for zone 2')
    fireEvent.change(bound, { target: { value } })
    fireEvent.blur(bound)
  }
  fireEvent.click(screen.getByRole('button', { name: '+ Add zone' }))

  enter('100')
  expect(screen.getByText('activityTables.zoneTable.orderError')).toBeInTheDocument()
  expect(save).toBeDisabled()

  // Without leaving the field: the button must not move when it is clicked.
  fireEvent.change(screen.getByLabelText('Upper bound for zone 2'), { target: { value: '300' } })
  expect(save).toBeEnabled()
  expect(screen.queryByText('activityTables.zoneTable.orderError')).not.toBeInTheDocument()
  fireEvent.click(save)
  await waitFor(() =>
    expect(updateTrainingZones).toHaveBeenLastCalledWith(expect.objectContaining({ zone_highs: [220, 300, 9999] })),
  )
})

function renderWithProviders(ui: React.ReactElement) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(ui, {
    wrapper: ({ children }) => (
      <QueryClientProvider client={queryClient}>
        <ToastProvider>{children}</ToastProvider>
      </QueryClientProvider>
    ),
  })
}

function sportZones(): SportZones {
  return {
    sport: 1,
    sub_sport: 0,
    sport_type: 'running',
    sub_type: 'generic',
    sport_label: 'Running',
    zones: {
      [ZONE_TYPES.HR]: {
        source_type: 'manual',
        threshold_heart_rate: 165,
        zone_names: ['Z1', 'Z2'],
        zone_highs: [140, 9999],
      },
      [ZONE_TYPES.POWER]: {
        source_type: 'manual',
        functional_threshold_power: 280,
        zone_names: ['Z1', 'Z2'],
        zone_highs: [220, 9999],
      },
      [ZONE_TYPES.SPEED]: {
        source_type: 'manual',
        threshold_speed_mps: 10,
        zone_names: ['Z1', 'Z2'],
        zone_highs: [5, 9999],
      },
    },
  }
}
