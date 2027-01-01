import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import { i18n } from '@/i18n/i18n'
import { ExportImportProgress } from './ExportImportProgress'
import { importCurrentModuleLabel, importFoundLabel, importJobErrorLabel } from './importLabels'

describe('importCurrentModuleLabel and ExportImportProgress', () => {
  it('explains how to retry an import with unreadable privacy zones', async () => {
    await i18n.changeLanguage('en')
    const message = importJobErrorLabel('privacy_zones: privacy zones not recognized', i18n.t.bind(i18n))
    expect(message).toContain('Activities were not imported')
    expect(message).toContain('Check the addresses')
  })

  it.each(['de', 'en', 'fr', 'it', 'es'])('explains an unsupported export language (%s)', async language => {
    await i18n.changeLanguage(language)
    const t = i18n.t.bind(i18n)
    const message = importJobErrorLabel('activities: unsupported export language', t)
    expect(message).toContain(t('importsPage.diagnostics.unsupportedLanguage'))
    expect(message).toContain('Strava')
  })

  it('says that a part of the export could not be read instead of counting nothing', async () => {
    await i18n.changeLanguage('en')
    const t = i18n.t.bind(i18n)
    const stats = { existing: 0, new: 0, unreadable: true }

    expect(importFoundLabel({ ...stats, found: 0 }, t)).toBe('Could not be read')
    expect(importFoundLabel({ ...stats, found: 3 }, t)).toBe('3 found · Some parts could not be read')
  })

  it('renders localized category names with item counters and supports courses and routes', async () => {
    await i18n.changeLanguage('en')
    const t = i18n.t.bind(i18n)

    expect(importCurrentModuleLabel('4/8', t)).toBe('4/8')
    expect(importCurrentModuleLabel('secret: 4/8', t)).toBe('Current module: Unknown import category')
    expect(importCurrentModuleLabel('activities: 3/10', t)).toBe('Current module: Activities (3/10)')
    expect(importCurrentModuleLabel('courses: 2/5', t)).toBe('Current module: Planned routes (2/5)')
    expect(importCurrentModuleLabel('routes: 1/4', t)).toBe('Current module: Planned routes (1/4)')
    expect(importCurrentModuleLabel('privacy_zones: 1/2', t)).toBe('Current module: Privacy zones (1/2)')
    expect(importCurrentModuleLabel('gear: 2/4', t)).toBe('Current module: Gear (2/4)')
    expect(importCurrentModuleLabel('activities', t)).toBe('Current module: Activities')

    // Arbitrary or untrusted text falls back to the unknown label without echoing it.
    const fallback = importCurrentModuleLabel('activities: /tmp/private/export.fit', t)
    expect(fallback).toBe('Current module: Unknown import category')
    expect(fallback).not.toContain('/tmp/private')
  })

  it('discards an unknown label or format even when the suffix is a recognized reason', async () => {
    await i18n.changeLanguage('en')
    const t = i18n.t.bind(i18n)
    for (const msg of [
      'gear/private file 314 (json): file too large',
      'activities/activity row 314 (private): file too large',
      'gear/gear file 314 (json): private response',
      'private: file too large',
    ]) {
      expect(importJobErrorLabel(msg, t)).toBe('Processing failed')
    }
  })

  it('renders the parsed progress label in ExportImportProgress', async () => {
    await i18n.changeLanguage('de')
    render(
      <ExportImportProgress
        jobId="job-1"
        job={{
          id: 'job-1',
          status: 'running',
          total_modules: 3,
          completed_modules: 1,
          current_module: 'courses: 2/5',
          started_at: '2026-12-20T00:00:00Z',
          completed_at: null,
          created_at: '2026-12-20T00:00:00Z',
        }}
        importing={true}
        importError={null}
        log={[]}
      />,
    )

    expect(screen.getByText('Aktuelles Modul: Geplante Routen (2/5)')).toBeTruthy()
  })
})
