import { render, screen, within } from '@testing-library/react'
import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { ExportImportProgress } from './ExportImportProgress'
import type { ExportImportJob } from './exportImportApi'

const job: ExportImportJob = {
  id: 'job-1',
  status: 'completed',
  total_modules: 2,
  completed_modules: 2,
  current_module: null,
  started_at: null,
  completed_at: null,
  created_at: '2026-01-01T10:00:00Z',
}

function show(changes: Partial<ExportImportJob>) {
  return render(
    <ExportImportProgress jobId="job-1" job={{ ...job, ...changes }} importing={false} importError={null} log={[]} />,
  )
}

const cells = (name: string) =>
  within(screen.getByRole('row', { name: new RegExp(`^${name}`) }))
    .getAllByRole('cell')
    .map(cell => cell.textContent)

beforeAll(() => {
  Element.prototype.scrollIntoView = vi.fn()
})
beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('ExportImportProgress', () => {
  it('lists what became of every kind of item and what is left to check', () => {
    show({
      module_results: [
        {
          kind: 'gear',
          created: 1,
          skipped: 2,
          open: 0,
          failed: 0,
          review: [
            { reason: 'gear_type', count: 1, names: ['Smash: Racket'] },
            { reason: 'purchase_date', count: 1, names: ['Smash: soon'] },
          ],
        },
        {
          kind: 'parts',
          created: 3,
          skipped: 0,
          open: 1,
          failed: 0,
          review: [{ reason: 'part_type', count: 2, names: ['Gravel: Alpha'] }],
        },
        {
          kind: 'courses',
          created: 1,
          skipped: 0,
          open: 0,
          failed: 0,
          review: [{ reason: 'route_sport', count: 1, names: ['Round trip'] }],
        },
      ],
    })
    expect(cells('Gear')).toEqual(['1', '2', '0', '0'])
    expect(cells('Parts')).toEqual(['3', '0', '1', '0'])
    expect(cells('Planned routes')).toEqual(['1', '0', '0', '0'])
    expect(screen.getByRole('link', { name: /1 item of gear has an unknown type/ })).toHaveAttribute('href', '/gear')
    expect(screen.getByRole('link', { name: /purchase date of 1 item of gear could not be read/ })).toBeInTheDocument()
    expect(screen.getByText('Gravel: Alpha …')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /2 parts have an unknown part type/ })).toHaveAttribute(
      'href',
      '/gear?tab=review',
    )
    expect(screen.getByRole('link', { name: /1 route has no sport yet/ })).toHaveAttribute('href', '/routes')
    // No activity was imported, so none is announced.
    expect(screen.queryByText(/now visible in the activity list/)).not.toBeInTheDocument()
  })

  it('names activities to check against their recording', () => {
    show({
      module_results: [
        {
          kind: 'activities',
          created: 2,
          skipped: 1,
          open: 0,
          failed: 0,
          review: [
            { reason: 'not_trimmed', count: 1, names: ['Morning ride'] },
            { reason: 'shared_recording', count: 1, names: ['Second half'] },
            { reason: 'id_taken', count: 1, names: ['Swim leg'] },
          ],
        },
      ],
    })
    expect(screen.getByRole('link', { name: /period of 1 activity .* does not fit its recording/ })).toHaveAttribute(
      'href',
      '/activities',
    )
    expect(screen.getByRole('link', { name: /1 activity .* same recording as another one/ })).toBeInTheDocument()
    expect(screen.getByText('Second half')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /1 activity .* already linked to another/ })).toBeInTheDocument()
  })

  it('names deleted activities that were left out', () => {
    show({
      module_results: [
        {
          kind: 'activities',
          created: 0,
          skipped: 3,
          open: 0,
          failed: 0,
          review: [
            { reason: 'deleted', count: 2, names: ['2026-01-02', '2026-01-03'] },
            { reason: 'legs_kept', count: 1, names: ['2026-01-04'] },
          ],
        },
        {
          kind: 'routes',
          created: 0,
          skipped: 1,
          open: 0,
          failed: 0,
          review: [{ reason: 'route_deleted', count: 1, names: ['Synthetic route'] }],
        },
        {
          kind: 'media',
          created: 0,
          skipped: 4,
          open: 0,
          failed: 0,
          review: [
            { reason: 'media_deleted', count: 3, names: [] },
            { reason: 'recording_deleted', count: 1, names: [] },
          ],
        },
      ],
    })
    expect(screen.getByText(/1 deleted route was skipped/)).toBeInTheDocument()
    expect(screen.getByText('Synthetic route')).toBeInTheDocument()
    expect(screen.getByText(/3 photos and videos of deleted activities were not imported/)).toBeInTheDocument()
    expect(screen.getByText(/1 activity in the export belongs to a recording you deleted/)).toBeInTheDocument()
    expect(screen.getByText(/2 .*deleted/)).toBeInTheDocument()
    expect(screen.getByText('2026-01-02, 2026-01-03')).toBeInTheDocument()
    expect(screen.getByText(/1 multisport activity .*kept its legs/)).toBeInTheDocument()
    expect(screen.getByText('2026-01-04')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /deleted/ })).not.toBeInTheDocument()
  })

  it('shows a failed import with its counts', () => {
    show({
      status: 'failed',
      errors: ['gear/gear row 1: database error'],
      module_results: [{ kind: 'gear', created: 0, skipped: 0, open: 0, failed: 1 }],
    })
    expect(screen.getByText('Import failed.')).toBeInTheDocument()
    expect(cells('Gear')).toEqual(['0', '0', '0', '1'])
    expect(screen.queryByText(/^Completed/)).not.toBeInTheDocument()
    // Without a known reason the message of the server is all there is.
    expect(screen.getByText('Gear · Row 1 — Database error')).toBeVisible()
  })

  it('names the reasons of failures and keeps the raw messages closed', () => {
    show({
      status: 'failed',
      errors: ['gear/gear row 1: database error'],
      module_results: [
        {
          kind: 'gear',
          created: 0,
          skipped: 0,
          open: 0,
          failed: 3,
          failures: [
            { reason: 'file_unreadable', count: 1, names: ['bikes.csv'] },
            { reason: 'entry_not_saved', count: 1, names: ['Gravel'] },
            { reason: 'module_aborted', count: 1, names: [] },
          ],
        },
      ],
    })
    const failures = within(screen.getByRole('region', { name: 'Not imported, or not completely' }))
    expect(failures.getByText('1 file of the export could not be read.')).toBeInTheDocument()
    expect(failures.getByText('1 entry could not be saved.')).toBeInTheDocument()
    expect(failures.getByText('Gear: the import ended early. Some entries may be missing.')).toBeInTheDocument()
    expect(screen.getByText('Gear · Row 1 — Database error')).not.toBeVisible()
  })

  it('counts corrected items only if there are any', () => {
    const row = { kind: 'gear', created: 1, updated: 0, skipped: 2, open: 0, failed: 0 }
    const { unmount } = show({ module_results: [row] })
    expect(screen.queryByRole('columnheader', { name: 'Updated' })).not.toBeInTheDocument()
    unmount()
    show({ module_results: [{ ...row, updated: 3 }] })
    expect(cells('Gear')).toEqual(['1', '3', '2', '0', '0'])
  })
})
