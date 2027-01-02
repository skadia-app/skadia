import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ActiveJob } from '@/api/jobs'
import { i18n } from '@/i18n/i18n'
import { clearAll, ENRICHMENT_MODULES, updateModule } from '@/lib/useEnrichmentProgress'
import ActiveJobsIndicator from './ActiveJobsIndicator'

const mocks = vi.hoisted(() => ({
  jobs: [] as ActiveJob[],
  loaded: true,
  isAnyActive: false,
  transitions: vi.fn(),
}))

vi.mock('@/lib/useActiveJobs', () => ({
  useActiveJobs: () => mocks,
  useActiveJobTransitions: mocks.transitions,
}))
vi.mock('@/lib/useJobStream', () => ({ useJobStream: vi.fn() }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ user: { user_id: 'viewer' }, isAdmin: false }) }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

function makeJob(status: ActiveJob['status']): ActiveJob {
  return {
    id: `job-${status}`,
    job_type: 'activity_recompute',
    status,
    progress_current: 2,
    progress_total: 8,
    started_at: '2026-01-02T10:00:00Z',
  }
}

function Address() {
  const { pathname, search } = useLocation()
  return <p>{pathname + search}</p>
}

describe('active jobs popover', () => {
  beforeEach(async () => {
    clearAll()
    mocks.jobs = []
    mocks.loaded = true
    mocks.isAnyActive = false
    mocks.transitions.mockClear()
    await i18n.changeLanguage('en')
  })

  it.each([
    ['garmin.fetch', 'running', '/imports?source=garmin'],
    ['garmin.fetch', 'failed', '/imports?source=garmin'],
    ['garmin_import', 'running', '/imports?source=garmin&job=job-1'],
    ['strava_import', 'running', '/imports?source=strava&job=job-1'],
    ['komoot_import', 'running', '/imports?source=komoot&job=job-1'],
    ['strava_import', 'completed', '/imports?view=history'],
    ['komoot_import', 'failed', '/imports?view=history'],
    ['garmin_import', 'cancelled', '/imports?view=history'],
    ['strava_import', 'cancelled', '/imports?view=history'],
    ['komoot_import', 'cancelled', '/imports?view=history'],
  ] as const)('leads from %s (%s) to its page and closes', async (job_type, status, page) => {
    mocks.jobs = [{ ...makeJob(status), id: 'job-1', job_type, user_id: 'viewer' }]
    mocks.isAnyActive = status === 'running'
    render(
      <MemoryRouter>
        <ActiveJobsIndicator />
        <Address />
      </MemoryRouter>,
    )
    await userEvent.click(screen.getByRole('button'))
    await userEvent.click(screen.getByRole('link'))
    expect(screen.getByText(page)).toBeInTheDocument()
    expect(screen.queryByText('Jobs')).not.toBeInTheDocument()
  })

  it.each([
    { job_type: 'garmin.fetch', user_id: 'someone-else' },
    { job_type: 'activity_recompute', user_id: 'viewer' },
  ] as const)('does not link $job_type of $user_id', async job => {
    mocks.jobs = [{ ...makeJob('running'), ...job }]
    mocks.isAnyActive = true
    render(<ActiveJobsIndicator />)
    await userEvent.click(screen.getByTitle('Running jobs'))
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })

  it.each([false, true])('hides an empty indicator with loaded=%s', loaded => {
    mocks.loaded = loaded
    const { container } = render(<ActiveJobsIndicator />)
    expect(container).toBeEmptyDOMElement()
  })

  it('keeps the active empty-state while waiting for job rows', async () => {
    mocks.loaded = false
    mocks.isAnyActive = true
    render(<ActiveJobsIndicator />)
    await userEvent.click(screen.getByTitle('Running jobs'))
    expect(screen.getByText('No running jobs')).toBeInTheDocument()
    expect(mocks.transitions).toHaveBeenLastCalledWith(undefined)
  })

  it('does not reopen the panel automatically after its last job disappears', async () => {
    mocks.jobs = [makeJob('running')]
    mocks.isAnyActive = true
    const { rerender } = render(<ActiveJobsIndicator />)
    await userEvent.click(screen.getByTitle('Running jobs'))
    expect(screen.getByText('Jobs')).toBeInTheDocument()
    mocks.jobs = []
    mocks.isAnyActive = false
    rerender(<ActiveJobsIndicator />)
    mocks.jobs = [makeJob('running')]
    mocks.isAnyActive = true
    rerender(<ActiveJobsIndicator />)
    expect(screen.queryByText('Jobs')).not.toBeInTheDocument()
    expect(mocks.transitions).toHaveBeenLastCalledWith(mocks.jobs)
  })

  it('counts running jobs separately from pending and completed module enrichment', async () => {
    mocks.jobs = [makeJob('completed'), makeJob('running')]
    mocks.isAnyActive = true
    for (const module of ENRICHMENT_MODULES) updateModule('enrich-active', module, 'done')
    updateModule('enrich-active', 'summits', 'running')
    updateModule('enrich-pending', 'summits', 'pending')
    for (const module of ENRICHMENT_MODULES) updateModule('enrich-ended', module, 'done')
    updateModule('enrich-ended', 'lifts', 'error')
    const { container } = render(<ActiveJobsIndicator />)
    const button = screen.getByTitle('Running jobs')
    expect(button).toHaveTextContent('2')
    await userEvent.click(button)
    expect(screen.getByText('Running')).toBeInTheDocument()
    expect(screen.getByText('Recently finished')).toBeInTheDocument()
    expect(screen.getByText('10/11 - Summits')).toBeInTheDocument()
    expect(screen.getByText('0/11 modules')).toBeInTheDocument()
    expect(screen.getByText('Done (1 errors)')).toBeInTheDocument()
    const widths = Array.from(container.querySelectorAll<HTMLElement>('[style*="width:"]'), el => el.style.width)
    expect(widths).toEqual(['91%', '0%', '25%', '100%'])
  })
})
