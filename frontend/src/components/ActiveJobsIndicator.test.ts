import { describe, expect, it } from 'vitest'
import type { ActiveJob } from '@/api/jobs'
import {
  ENRICHMENT_MODULES,
  type EnrichmentActivityProgress,
  type EnrichmentModule,
  type ModuleStatus,
} from '@/lib/useEnrichmentProgress'
import { isEnrichmentActive, isEnrichmentRunning, sortActiveJobsForDisplay } from './ActiveJobsIndicator'

function makeJob(overrides: Partial<ActiveJob>): ActiveJob {
  return {
    id: 'job-1',
    job_type: 'activity_recompute',
    status: 'completed',
    progress_current: 1,
    progress_total: 1,
    started_at: '2026-12-06T00:00:00Z',
    ...overrides,
  }
}

describe('sortActiveJobsForDisplay', () => {
  it('always places running jobs ahead of newer completed and failed jobs', () => {
    const jobs: ActiveJob[] = [
      makeJob({
        id: 'completed-newest',
        status: 'completed',
        started_at: '2026-12-06T10:15:00Z',
        finished_at: '2026-12-06T10:15:05Z',
      }),
      makeJob({
        id: 'failed-recent',
        status: 'failed',
        started_at: '2026-12-06T10:12:00Z',
        finished_at: '2026-12-06T10:13:00Z',
      }),
      makeJob({
        id: 'running-long-osm',
        job_type: 'osm_import',
        status: 'running',
        started_at: '2026-12-06T10:00:00Z',
      }),
      makeJob({
        id: 'running-newer',
        job_type: 'garmin_import',
        status: 'running',
        started_at: '2026-12-06T10:10:00Z',
      }),
    ]

    const sorted = sortActiveJobsForDisplay(jobs)
    expect(sorted.map(j => j.id)).toEqual(['running-newer', 'running-long-osm', 'completed-newest', 'failed-recent'])
  })

  it('does not mutate the input array', () => {
    const jobs: ActiveJob[] = [
      makeJob({ id: 'done', status: 'completed', started_at: '2026-12-06T10:05:00Z' }),
      makeJob({ id: 'run', status: 'running', started_at: '2026-12-06T10:00:00Z' }),
    ]

    const sorted = sortActiveJobsForDisplay(jobs)
    expect(jobs[0].id).toBe('done')
    expect(sorted[0].id).toBe('run')
  })
})

describe('enrichment progress classification', () => {
  function makeEnrichment(
    defaultStatus: ModuleStatus,
    overrides: Partial<Record<EnrichmentModule, ModuleStatus>> = {},
  ): EnrichmentActivityProgress {
    const modules = {} as Record<EnrichmentModule, ModuleStatus>
    for (const mod of ENRICHMENT_MODULES) {
      modules[mod] = overrides[mod] ?? defaultStatus
    }
    return {
      activityId: 'act-1',
      startedAt: Date.now(),
      lastUpdate: Date.now(),
      modules,
    }
  }

  it('does not count all-pending enrichments in the running badge while keeping them out of finished', () => {
    const allPending = makeEnrichment('pending')
    expect(isEnrichmentRunning(allPending)).toBe(false)
    expect(isEnrichmentActive(allPending)).toBe(true)
  })

  it('counts enrichments with started modules as running and active', () => {
    expect(isEnrichmentRunning(makeEnrichment('done', { summits: 'running' }))).toBe(true)
    expect(isEnrichmentRunning(makeEnrichment('done', { lifts: 'pending' }))).toBe(true)
    expect(isEnrichmentActive(makeEnrichment('done', { lifts: 'pending' }))).toBe(true)
  })

  it('treats enrichments with only done/error modules as finished', () => {
    const finished = makeEnrichment('done', { surfaces: 'error' })
    expect(isEnrichmentRunning(finished)).toBe(false)
    expect(isEnrichmentActive(finished)).toBe(false)
  })
})
