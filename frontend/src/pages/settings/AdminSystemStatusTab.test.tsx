import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import AdminSystemStatusTab from './AdminSystemStatusTab'

const mocks = vi.hoisted(() => ({
  photoDetails: vi.fn(),
  downloadSystemStatusExport: vi.fn(),
  triggerBlobDownload: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/systemStatus', () => ({
  fetchSystemStatus: vi.fn(async () => ({
    schema_version: 1,
    generated_at: '2026-05-17T10:00:00Z',
    overall: 'degraded',
    build: {
      api: {
        service: 'api',
        git_commit: 'abc123456789',
        commit_time: '2026-05-17T09:58:00Z',
        build_time: '2026-05-17T10:00:00Z',
        config_version: '2',
      },
      ml: {
        service: 'ml',
        git_commit: 'ml123',
        commit_time: '2026-05-17T09:57:00Z',
        build_time: '2026-05-17T10:02:00Z',
      },
    },
    components: {
      db: {
        key: 'db',
        label: 'Database',
        state: 'degraded',
        reason_code: 'migration_dirty',
        checked_at: '2026-05-17T10:00:00Z',
      },
      timescale_compression: {
        key: 'timescale_compression',
        label: 'TimescaleDB compression',
        state: 'ok',
        checked_at: '2026-05-17T10:00:00Z',
      },
      storage: { key: 'storage', label: 'Storage', state: 'ok', checked_at: '2026-05-17T10:00:00Z' },
      jobs: {
        key: 'jobs',
        label: 'Jobs',
        state: 'ok',
        reason_code: 'future_scheduler_state',
        checked_at: '2026-05-17T10:00:00Z',
      },
      gdpr_artifacts: {
        key: 'gdpr_artifacts',
        label: 'GDPR artifacts',
        state: 'ok',
        checked_at: '2026-05-17T10:00:00Z',
      },
      api: { key: 'api', label: 'API', state: 'ok', checked_at: '2026-05-17T10:00:00Z' },
      ml: {
        key: 'ml',
        label: 'ML service',
        state: 'degraded',
        reason_code: 'ml_photo_model_unavailable',
        details: {
          version: 'v1',
          missing_role_count: '0',
          metrics_available: 'true',
          ...(mocks.photoDetails() ?? { image_model: 'failed', image_model_reason: 'space', text_model: 'ready' }),
        },
        checked_at: '2026-05-17T10:00:00Z',
      },
      nats: {
        key: 'nats',
        label: 'NATS / JetStream',
        state: 'unknown',
        reason_code: 'jetstream_introspection_unavailable',
        checked_at: '2026-05-17T10:00:00Z',
      },
      brouter: { key: 'brouter', label: 'BRouter', state: 'ok', checked_at: '2026-05-17T10:00:00Z' },
      badrouter: {
        key: 'badrouter',
        label: 'Skadia routing graph',
        state: 'missing_artifacts',
        reason_code: 'routing_tiles_missing',
        checked_at: '2026-05-17T10:00:00Z',
      },
      osm: {
        key: 'osm',
        label: 'OSM geodata',
        state: 'missing_artifacts',
        reason_code: 'missing_artifacts',
        checked_at: '2026-05-17T10:00:00Z',
      },
      dem: {
        key: 'dem',
        label: 'DEM',
        state: 'missing_artifacts',
        reason_code: 'dem_tiles_missing',
        checked_at: '2026-05-17T10:00:00Z',
      },
      coverage: {
        key: 'coverage',
        label: 'Coverage',
        state: 'missing_artifacts',
        reason_code: 'coverage_missing',
        checked_at: '2026-05-17T10:00:00Z',
      },
      tiles: {
        key: 'tiles',
        label: 'Map tiles',
        state: 'missing_artifacts',
        reason_code: 'pmtiles_missing',
        checked_at: '2026-05-17T10:00:00Z',
      },
    },
    feature_matrix: {
      routing: {
        key: 'routing',
        label: 'routing',
        state: 'degraded',
        reason_code: 'missing_artifacts',
        checked_at: '2026-05-17T10:00:00Z',
      },
      document_ml: {
        key: 'document_ml',
        label: 'document_ml',
        state: 'disabled',
        reason_code: 'storage_unavailable',
        checked_at: '2026-05-17T10:00:00Z',
      },
      future_pipeline: {
        key: 'future_pipeline',
        label: 'future_pipeline',
        state: 'degraded',
        reason_code: 'future_pipeline_reason',
        checked_at: '2026-05-17T10:00:00Z',
      },
    },
  })),
  downloadSystemStatusExport: mocks.downloadSystemStatusExport,
}))

vi.mock('@/lib/buildInfo', () => ({
  frontendBuildInfo: () => ({
    service: 'frontend',
    git_commit: 'front123',
    commit_time: '2026-05-17T09:59:00Z',
    build_time: '2026-05-17T10:01:00Z',
    config_version: '1',
  }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

vi.mock('@/lib/utils', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/utils')>()),
  triggerBlobDownload: mocks.triggerBlobDownload,
}))

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

describe('AdminSystemStatusTab', () => {
  it('renders overall system status', async () => {
    render(<AdminSystemStatusTab />, { wrapper })
    expect(await screen.findByText('Gesamtstatus')).toBeInTheDocument()
    expect(screen.getAllByText('Eingeschränkt').length).toBeGreaterThan(0)
    expect(screen.getAllByText('API').length).toBeGreaterThan(0)
    expect(screen.getByText('Frontend')).toBeInTheDocument()
    expect(screen.getByText('ML')).toBeInTheDocument()
    expect(screen.queryByText('migration_dirty', { exact: false })).not.toBeInTheDocument()
    expect(screen.getByText('Datenbankmigration', { exact: false })).toBeInTheDocument()
    expect(screen.getByText('Datenbank')).toBeInTheDocument()
    expect(screen.getByText('DSGVO-Artefakte')).toBeInTheDocument()
    expect(screen.getByText('ML-Dienst')).toBeInTheDocument()
    expect(screen.getByText('Zu wenig Speicherplatz')).toBeInTheDocument()
    expect(screen.getByText('Textmodell').nextElementSibling).toHaveTextContent('Bereit')
    expect(screen.queryByText('space')).not.toBeInTheDocument()
    expect(screen.getByText('BadRouter-Routinggraph')).toBeInTheDocument()
    expect(screen.getByText('Feature-Matrix')).toBeInTheDocument()
    expect(screen.getByText('Lokales Routing')).toBeInTheDocument()
    expect(screen.getByText('Dokumentverarbeitung')).toBeInTheDocument()
    expect(screen.queryByText('document_ml')).not.toBeInTheDocument()
    expect(screen.queryByText('storage_unavailable')).not.toBeInTheDocument()
    expect(screen.getByText('Speicher ist nicht verfügbar.')).toBeInTheDocument()
    expect(screen.queryByText('future_pipeline')).not.toBeInTheDocument()
    expect(screen.queryByText('future_pipeline_reason')).not.toBeInTheDocument()
    expect(screen.queryByText('future_scheduler_state')).not.toBeInTheDocument()
    expect(screen.getByText('Unbekanntes Feature')).toBeInTheDocument()
    expect(screen.getAllByText('Unbekannter Grund').length).toBeGreaterThanOrEqual(2)
    expect(screen.getByRole('button', { name: 'Diagnose exportieren' })).toBeInTheDocument()
  })

  it.each([
    [{ image_model: 'gpu', image_model_name: 'Intel Example' }, 'Grafikkarte', 'Intel Example'],
    [{ image_model: 'cpu', image_model_reason: 'memory' }, 'CPU', 'Zu wenig Grafikspeicher'],
    [{ image_model: 'idle', image_model_reason: 'check' }, 'Ruht', 'Prüfung der Grafikkarte fehlgeschlagen'],
    [{}, 'Unbekannt', 'Unbekannt'],
  ] as const)('shows the image device and fallback from %o', async (details, device, explanation) => {
    mocks.photoDetails.mockReturnValueOnce(details)
    render(<AdminSystemStatusTab />, { wrapper })
    const value = (await screen.findByText('Bildmodell')).nextElementSibling
    expect(value).toHaveTextContent(device)
    expect(value).toHaveTextContent(explanation)
    expect(screen.queryByText('image_model_name')).not.toBeInTheDocument()
  })

  it.each([
    [{ speech_model: 'gpu', speech_model_name: 'Intel Example' }, 'GrafikkarteIntel Example'],
    [{ speech_model: 'cpu', speech_model_reason: 'recording' }, 'CPUTestaufnahme fehlt'],
    [{ speech_model: 'off' }, 'Ausgeschaltet'],
    [{}, 'Unbekannt'],
  ] as const)('shows the speech model from %o', async (details, text) => {
    mocks.photoDetails.mockReturnValueOnce(details)
    render(<AdminSystemStatusTab />, { wrapper })
    const value = (await screen.findByText('Sprachmodell')).nextElementSibling
    expect(value?.textContent).toBe(text)
  })

  it('shows feedback when export fails', async () => {
    mocks.downloadSystemStatusExport.mockRejectedValueOnce(new Error('network'))
    render(<AdminSystemStatusTab />, { wrapper })
    await screen.findByText('Gesamtstatus')

    await userEvent.click(screen.getByRole('button', { name: 'Diagnose exportieren' }))

    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'error',
        title: 'Diagnose-Export fehlgeschlagen',
      }),
    )
  })
})
