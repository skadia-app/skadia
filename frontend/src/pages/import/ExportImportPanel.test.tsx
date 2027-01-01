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
vi.mock('./ExportImportProgress', () => ({
  ExportImportProgress: ({ importError }: { importError: string | null }) => <p>{importError}</p>,
}))

async function configureUpload(platform: 'garmin' | 'strava', withProfile = false, withMedia = false) {
  source.uploadZip.mockResolvedValue({
    source_path: '/synthetic-upload',
    scan_result: {
      activities: { found: 1, existing: 0, new: 1 },
      media: withMedia ? { found: 1, existing: 0, new: 1 } : undefined,
      profile: withProfile ? { found: 1, existing: 0, new: 1 } : undefined,
    },
  })
  const view = render(
    <QueryClientProvider client={new QueryClient()}>
      <ExportImportPanel platform={platform} pathImportEnabled={false} capsLoading={false} />
    </QueryClientProvider>,
  )
  const input = view.container.querySelector('input[type="file"]') as HTMLInputElement
  fireEvent.change(input, { target: { files: [new File(['fixture'], 'export.zip', { type: 'application/zip' })] } })
  return screen.findByText('importsPage.startImport')
}

async function selectUpload(platform: 'garmin' | 'strava') {
  fireEvent.click(await configureUpload(platform))
}

describe('uploaded export start retry', () => {
  beforeEach(() => vi.clearAllMocks())
  afterEach(() => {
    cleanup()
    localStorage.clear()
  })

  it('blocks reversed dates only while activities are selected and omits hidden dates', async () => {
    source.start.mockResolvedValue('job-1')
    const start = await configureUpload('garmin', true)
    fireEvent.change(screen.getByLabelText('importsPage.dateFrom'), { target: { value: '2026-03-02' } })
    fireEvent.change(screen.getByLabelText('importsPage.dateTo'), { target: { value: '2026-03-01' } })
    expect(screen.getByRole('alert').textContent).toBe('importsPage.diagnostics.invalidDateRange')
    fireEvent.click(start)
    expect(source.start).not.toHaveBeenCalled()
    fireEvent.click(screen.getByText('importsPage.categories.activities'))
    fireEvent.click(start)
    expect(source.start).toHaveBeenCalledWith('/synthetic-upload', ['profile'], {
      conflict_strategy: 'enrich_missing',
      categories: ['profile'],
    })
  })

  it.each(['garmin', 'strava'] as const)(
    'leaves deleted activities of a %s export out unless asked for them',
    async platform => {
      source.start.mockResolvedValue('job-1')
      const start = await configureUpload(platform, true)
      const box = () => screen.queryByRole('checkbox', { name: /importsPage\.skipDeleted\.label/ })
      expect(box()).toBeChecked()
      // Without activities there is nothing to leave out.
      fireEvent.click(screen.getByText('importsPage.categories.activities'))
      expect(box()).toBeNull()
      fireEvent.click(screen.getByText('importsPage.categories.activities'))
      fireEvent.click(box() as HTMLElement)
      expect(box()).not.toBeChecked()
      fireEvent.click(start)
      expect(source.start.mock.calls[0]?.[2]).toMatchObject({ include_deleted: true })
    },
  )

  it('offers the choice about deleted activities for the media of a Strava export alone', async () => {
    source.start.mockResolvedValue('job-1')
    const start = await configureUpload('strava', false, true)
    fireEvent.click(screen.getByText('importsPage.categories.activities'))
    const box = screen.getByRole('checkbox', { name: /skipDeleted\.label.*descWithMedia/ })
    fireEvent.click(box)
    fireEvent.click(start)
    expect(source.start.mock.calls[0]?.[1]).toEqual(['media'])
    expect(source.start.mock.calls[0]?.[2]).toMatchObject({ include_deleted: true })
    cleanup()
    await configureUpload('strava', true)
    expect(screen.queryByText('importsPage.skipDeleted.descWithMedia')).toBeNull()
  })

  it('submits the selected day and duplicate policy together', async () => {
    source.start.mockResolvedValue('job-1')
    const start = await configureUpload('strava')
    for (const key of ['dateFrom', 'dateTo']) {
      fireEvent.change(screen.getByLabelText('importsPage.' + key), { target: { value: '2026-03-02' } })
    }
    fireEvent.click(screen.getByText('importsPage.conflict.replaceAll.label'))
    fireEvent.click(start)
    expect(source.start).toHaveBeenCalledWith('/synthetic-upload', ['activities'], {
      conflict_strategy: 'replace_all',
      categories: ['activities'],
      date_from: '2026-03-02',
      date_to: '2026-03-02',
    })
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
    expect(screen.queryByText('importsPage.startImport')).toBeNull()
    expect(screen.getByText('importsPage.uploadZip')).toBeTruthy()
    expect(source.start).toHaveBeenCalledTimes(1)
  })
})

describe('export language', () => {
  const rejected = () => new ApiError(422, '', { code: 'import_unsupported_language' })
  const modalTitle = 'importsPage.sources.strava.language.unsupportedTitle'

  function renderPanel(platform: 'garmin' | 'strava', pathImportEnabled = false) {
    return render(
      <QueryClientProvider client={new QueryClient()}>
        <ExportImportPanel platform={platform} pathImportEnabled={pathImportEnabled} capsLoading={false} />
      </QueryClientProvider>,
    )
  }

  beforeEach(() => vi.clearAllMocks())
  afterEach(() => {
    cleanup()
    localStorage.clear()
  })

  it('names the readable languages before a Strava import only', () => {
    renderPanel('strava')
    expect(screen.getByText('importsPage.sources.strava.language.notice')).toBeTruthy()
    expect(screen.getByRole('link').getAttribute('href')).toBe('https://www.strava.com/settings/email')
    cleanup()
    renderPanel('garmin')
    expect(screen.queryByText('importsPage.sources.strava.language.notice')).toBeNull()
  })

  it('explains a rejected upload in a dialog', async () => {
    source.uploadZip.mockRejectedValue(rejected())
    const view = renderPanel('strava')
    const input = view.container.querySelector('input[type="file"]') as HTMLInputElement
    fireEvent.change(input, { target: { files: [new File(['fixture'], 'export.zip', { type: 'application/zip' })] } })
    expect(await screen.findByRole('dialog', { name: modalTitle })).toBeTruthy()
    fireEvent.click(screen.getByText('common.close'))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.getByText('importsPage.diagnostics.unsupportedLanguage')).toBeTruthy()
    expect(screen.queryByText('importsPage.startImport')).toBeNull()
  })

  it('explains a rejected directory in a dialog, but no other scan error', async () => {
    source.scan.mockRejectedValueOnce(new ApiError(400, '', { code: 'import_source_unavailable' }))
    source.scan.mockRejectedValueOnce(rejected())
    renderPanel('strava', true)
    fireEvent.change(screen.getByRole('textbox'), { target: { value: '/synthetic-export' } })
    fireEvent.click(screen.getByText('importsPage.analyze'))
    await screen.findByText('importsPage.diagnostics.sourceUnavailable')
    expect(screen.queryByRole('dialog')).toBeNull()
    fireEvent.click(screen.getByText('importsPage.analyze'))
    expect(await screen.findByRole('dialog', { name: modalTitle })).toBeTruthy()
  })
})
