import { fireEvent, cleanup, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { ExportImportPanel } from './ExportImportPanel'

const source = vi.hoisted(() => ({
  uploadZip: vi.fn(),
  start: vi.fn(),
  scan: vi.fn(),
  fetchJob: vi.fn(),
}))
vi.mock('./exportImportApi', () => ({ exportImportApi: { garmin: source, strava: source } }))
vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key }) }))
vi.mock('@/hooks/useImportJobPolling', () => ({ useImportJobPolling: () => {} }))
vi.mock('./useImportJobLifecycle', () => ({ useImportJobCompletion: () => {}, useImportJobReconnect: () => {} }))
vi.mock('./ImportJobLog', () => ({
  useImportJobLog: () => ({ log: [], appendLog: () => {}, clearLog: () => {} }),
}))
vi.mock('./ExportImportPhases', () => ({
  StepIndicator: () => null,
  ScanResultsView: () => null,
  ConfigPhase: ({ onStart }: { onStart: () => void }) => <button onClick={onStart}>Start selected import</button>,
}))
vi.mock('./ExportImportProgress', () => ({
  ExportImportProgress: ({ importError }: { importError: string | null }) => <p>{importError}</p>,
}))

async function selectUpload(platform: 'garmin' | 'strava') {
  source.uploadZip.mockResolvedValue({
    source_path: '/synthetic-upload',
    scan_result: { activities: { found: 1, existing: 0, new: 1 } },
  })
  const view = render(
    <QueryClientProvider client={new QueryClient()}>
      <ExportImportPanel platform={platform} pathImportEnabled={false} capsLoading={false} />
    </QueryClientProvider>,
  )
  const input = view.container.querySelector('input[type="file"]') as HTMLInputElement
  fireEvent.change(input, { target: { files: [new File(['fixture'], 'export.zip', { type: 'application/zip' })] } })
  fireEvent.click(await screen.findByText('Start selected import'))
}

describe('uploaded export start retry', () => {
  beforeEach(() => vi.clearAllMocks())
  afterEach(() => {
    cleanup()
    localStorage.clear()
  })

  it.each(['garmin', 'strava'] as const)('keeps the %s upload and selection for a normal retry', async platform => {
    source.start.mockRejectedValueOnce(new ApiError(409, '', { code: 'import_upload_busy' })).mockResolvedValue('job-1')
    await selectUpload(platform)
    fireEvent.click(await screen.findByText('common.retry'))
    await waitFor(() => expect(source.start).toHaveBeenCalledTimes(2))
    expect(source.start.mock.calls[0]).toEqual([
      '/synthetic-upload',
      ['activities'],
      { conflict_strategy: 'enrich_missing', categories: ['activities'] },
    ])
    expect(source.start.mock.calls[1]).toEqual(source.start.mock.calls[0])
    expect(source.uploadZip).toHaveBeenCalledTimes(1)
    expect(source.scan).not.toHaveBeenCalled()
  })

  it.each(['garmin', 'strava'] as const)('requires a new %s upload after expiration', async platform => {
    source.start.mockRejectedValueOnce(new ApiError(409, '', { code: 'import_upload_unavailable' }))
    await selectUpload(platform)
    await screen.findByText('importsPage.diagnostics.uploadUnavailable')
    expect(screen.queryByText('common.retry')).toBeNull()
    fireEvent.click(screen.getByText('importsPage.startNewImport'))
    expect(screen.queryByText('Start selected import')).toBeNull()
    expect(screen.getByText('importsPage.uploadZip')).toBeTruthy()
    expect(source.start).toHaveBeenCalledTimes(1)
  })
})
