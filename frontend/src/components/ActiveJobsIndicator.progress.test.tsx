import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ActiveJob } from '@/api/jobs'
import { i18n } from '@/i18n/i18n'
import { JobRow } from './ActiveJobsIndicator'

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

function renderJob(overrides: Partial<ActiveJob> = {}) {
  const job: ActiveJob = {
    id: 'job-progress',
    job_type: 'activity_recompute',
    status: 'running',
    progress_current: 2,
    progress_total: 8,
    started_at: '2026-01-02T10:00:00Z',
    ...overrides,
  }
  return render(<JobRow job={job} viewer={{ userId: 'viewer', isAdmin: false }} />)
}

function expectProgress(container: HTMLElement, width: string | null) {
  const bar = container.querySelector('[style*="width:"]')
  if (width === null) {
    expect(bar).not.toBeInTheDocument()
    expect(container.querySelector('[style*="linear-gradient"]')).toBeInTheDocument()
  } else {
    expect(bar).toHaveStyle({ width })
    expect(container.querySelector('[style*="linear-gradient"]')).not.toBeInTheDocument()
  }
}

describe('job progress presentation', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    vi.spyOn(Date, 'now').mockReturnValue(Date.parse('2026-01-02T10:05:00Z'))
  })

  afterEach(() => vi.restoreAllMocks())

  it.each([
    ['segment_recompute', '2 / 8 activities to recompute'],
    ['segment_recalculation', '2 / 8 activities to recompute'],
    ['photo_preview_recompute', '2 / 8 photos processed'],
    ['photo_thumb_recompute', '2 / 8 photos processed'],
    ['photo_clip_embed', '2 / 8 photos indexed'],
    ['photo_embed_backfill', '2 / 8 photos indexed'],
    ['phash_backfill', '2 / 8 photos analyzed'],
    ['tile_build', '2 / 8 tiles'],
    ['activity_recompute_all', '2 / 8 activities'],
    ['activity_recompute', '2 / 8 activities'],
    ['fusion_queue_compute', '2 / 8 pairs compared'],
    ['garmin_import', '2 / 8 categories'],
    ['strava_import', '2 / 8 categories'],
    ['komoot_import', '2 / 8 tours'],
    ['future_job_type', '25%'],
  ])('keeps the count unit and elapsed time for %s', (job_type, label) => {
    const { container } = renderJob({ job_type })
    expect(screen.getByText(`${label} - 5min ago`)).toBeInTheDocument()
    expectProgress(container, '25%')
  })

  it('uses the landmark phase instead of the tile count', () => {
    renderJob({ job_type: 'tile_build', phase: 'landmarks:collect' as ActiveJob['phase'] })
    expect(screen.getByText('Landmark preprocessing - 5min ago')).toBeInTheDocument()
    expect(screen.queryByText(/tiles -/)).not.toBeInTheDocument()
  })

  it('keeps segment names and the unnamed segment fallback', () => {
    const { rerender } = renderJob({ job_type: 'segment_recalculation', entity_name: 'Sample segment' })
    expect(screen.getByText('Segment "Sample segment"')).toBeInTheDocument()
    rerender(
      <JobRow
        job={{
          id: 'segment-job',
          job_type: 'segment_recompute',
          status: 'completed',
          progress_current: 0,
          progress_total: 0,
          started_at: '2026-01-02T10:00:00Z',
        }}
        viewer={{ userId: 'viewer', isAdmin: false }}
      />,
    )
    expect(screen.getByText('Segment "Segment"')).toBeInTheDocument()
  })

  it.each(['osm_import', 'osm_enrichment'])('uses download bytes as progress for %s', job_type => {
    const { container } = renderJob({ job_type, phase: 'download', entity_name: 'Sample area' })
    expect(screen.getByText('Downloading')).toBeInTheDocument()
    expect(screen.getByText('(Sample area)')).toBeInTheDocument()
    expect(screen.getByText('5min ago')).toBeInTheDocument()
    expectProgress(container, '25%')
  })

  it.each([
    ['osm_import', 1000, null],
    ['osm_enrichment', 100, null],
    ['osm_enrichment', 101, '2%'],
    ['osm_enrichment', 0, null],
  ])('distinguishes phase counts from way counts for %s with total %s', (job_type, progress_total, width) => {
    const { container } = renderJob({ job_type, progress_total, phase: 'enrichment' })
    expectProgress(container, width)
    expect(screen.queryByText(/ways$/) !== null).toBe(job_type === 'osm_enrichment' && progress_total > 100)
  })

  it('formats large enrichment way counts and prefers a structured phase message', () => {
    renderJob({
      job_type: 'osm_enrichment',
      phase: 'enrichment',
      progress_current: 4400,
      progress_total: 4500000,
      message_code: 'jobs.phase.splitting',
    })
    expect(screen.getByText('4.4k / 4.5M ways')).toBeInTheDocument()
    expect(screen.getByText('Phase 2/2 - Splitting')).toBeInTheDocument()
    expect(screen.queryByText('Phase 1/2 - Enriching')).not.toBeInTheDocument()
  })

  it.each([0, 8])('keeps data-import phase numbering separate from the bar at total %s', progress_total => {
    const { container } = renderJob({ job_type: 'data_import', phase: 'data_import_activities', progress_total })
    expect(screen.getByText('Importing activities')).toBeInTheDocument()
    expect(screen.getByText(`Phase 3 / ${progress_total} - 5min ago`)).toBeInTheDocument()
    expectProgress(container, progress_total ? '25%' : null)
  })

  it('does not expose a data-import phase message without a phase', () => {
    renderJob({ job_type: 'data_import', message_code: 'jobs.phase.download' })
    expect(screen.queryByText('Downloading')).not.toBeInTheDocument()
    expect(screen.getByText('Phase 3 / 8 - 5min ago')).toBeInTheDocument()
  })

  it.each(['completed', 'failed', 'cancelled'] as const)('does not keep data-import progress after %s', status => {
    const { container } = renderJob({ job_type: 'data_import', status, phase: 'data_import_activities' })
    expect(container.querySelectorAll('p')).toHaveLength(1)
    expect(container.querySelector('[style]')).not.toBeInTheDocument()
  })

  it.each(['completed', 'failed', 'cancelled'] as const)(
    'shows OSM terminal messages without progress for %s',
    status => {
      const { container } = renderJob({
        job_type: 'osm_import',
        status,
        phase: 'download',
        message_code: 'jobs.phase.splitting',
      })
      expect(screen.getByText('Phase 2/2 - Splitting')).toBeInTheDocument()
      expect(screen.queryByText('Downloading')).not.toBeInTheDocument()
      expect(container.querySelector('[style]')).not.toBeInTheDocument()
    },
  )

  it.each([
    ['running', 8, '2 / 8 activities - 5min ago'],
    ['running', 0, 'Downloading'],
    ['completed', 8, 'Downloading'],
    ['failed', 8, 'Downloading'],
    ['cancelled', 8, 'Cancelled'],
  ] as const)(
    'preserves structured-message precedence for standard %s jobs with total %s',
    (status, progress_total, text) => {
      const { container } = renderJob({ status, progress_total, message_code: 'jobs.phase.download' })
      expect(screen.getByText(text)).toBeInTheDocument()
      if (status !== 'running') expect(container.querySelector('[style]')).not.toBeInTheDocument()
    },
  )

  it.each([
    ['completed', 'Completed'],
    ['failed', 'Failed'],
    ['cancelled', 'Cancelled'],
  ] as const)('falls back to the %s status when no translated message exists', (status, label) => {
    renderJob({ status, phase: 'value_check_preview', message_code: 'missing.job.message' })
    expect(screen.getByText(label)).toBeInTheDocument()
    expect(screen.getByText('Preview')).toBeInTheDocument()
  })

  it.each([
    ['2026-01-02T10:04:59Z', 'just started'],
    ['2026-01-02T10:04:00Z', '1min ago'],
    ['2026-01-02T09:00:00Z', '1h 05min ago'],
  ])('formats elapsed time from %s', (started_at, label) => {
    const { container } = renderJob({ started_at, progress_total: 0 })
    expect(screen.getByText(label)).toBeInTheDocument()
    expectProgress(container, null)
  })

  it('rerenders progress text in the selected language', async () => {
    await i18n.changeLanguage('de')
    renderJob({ job_type: 'komoot_import' })
    expect(screen.getByText('2 / 8 Touren - seit 5min')).toBeInTheDocument()
  })
})
