import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ActiveJob } from '@/api/jobs'
import { i18n } from '@/i18n/i18n'
import { JobRow } from './ActiveJobsIndicator'

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

function row(overrides: Partial<ActiveJob>) {
  const job: ActiveJob = {
    id: 'job-1',
    job_type: 'fusion_queue_compute',
    status: 'running',
    progress_current: 2,
    progress_total: 7,
    started_at: '2026-12-08T10:00:00Z',
    ...overrides,
  }
  render(<JobRow job={job} viewer={{ userId: 'user-1', isAdmin: false }} />)
}

describe('recording comparison job row', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('tells a search of all recordings from one of the changed ones', () => {
    row({ phase: 'fusion_full_check' })
    expect(screen.getByText('Comparing all recordings')).toBeInTheDocument()
    expect(screen.getByText(/2 \/ 7 pairs compared/)).toBeInTheDocument()
    row({ phase: 'fusion_change_check', progress_total: 0 })
    expect(screen.getByText('Comparing new and changed recordings')).toBeInTheDocument()
  })

  it('drops the phase when the job has ended', () => {
    row({ phase: 'fusion_change_check', status: 'completed' })
    expect(screen.getByText('Compare recordings')).toBeInTheDocument()
    expect(screen.queryByText('Comparing new and changed recordings')).not.toBeInTheDocument()
  })
})
