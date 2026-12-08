import '@testing-library/jest-dom/vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { GeoArea } from '@/api/geodata'
import type { ActiveJob } from '@/api/jobs'
import AreaTable, { type AreaTableProps } from './AreaTable'
import { makeArea } from './geodataTestData'

const NOW = new Date('2026-12-08T12:00:00Z')

function renderTable(areas: GeoArea[], props: Partial<AreaTableProps> = {}) {
  const handlers = {
    onAction: vi.fn(),
    onEdit: vi.fn(),
    onToggleAutoUpdate: vi.fn(),
    onDelete: vi.fn(),
  }
  render(<AreaTable areas={areas} refreshEnabled now={NOW} {...handlers} {...props} />)
  return handlers
}

function row(name: string) {
  return screen.getByRole('rowheader', { name }).closest('tr') as HTMLElement
}

describe('AreaTable', () => {
  it('shows an up-to-date row with its features, cells, data date and the update action', async () => {
    const h = renderTable([makeArea()])
    const r = row('Region A')
    expect(within(r).getByText('Karte · Höhe · BRouter')).toBeInTheDocument()
    expect(within(r).getByText(/Kartendaten ✓/)).toBeInTheDocument()
    expect(within(r).getByText(/Höhendaten 36\/36/)).toBeInTheDocument()
    expect(within(r).getByText('01.12.2026')).toBeInTheDocument()
    expect(within(r).getByText('aktuell')).toBeInTheDocument()
    await userEvent.click(within(r).getByRole('button', { name: 'Aktualisieren' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.objectContaining({ id: 'region-a' }), 'refresh')
  })

  it('shows empty and neutral cell counts', () => {
    renderTable([
      makeArea({
        features: ['osm_data', 'elevation', 'coverage', 'routing_badrouter'],
        features_status: {
          elevation: { state: 'ok', cells_present: 85, cells_empty: 0, cells_failed: 0, cells_total: 99 },
          routing_badrouter: { state: 'ok', cells_present: 33, cells_empty: 3, cells_failed: 0, cells_total: 36 },
        },
      }),
    ])
    expect(screen.getByText(/Höhendaten 85 von 99 Zellen, übrige ohne Daten oder nie gebaut/)).toBeInTheDocument()
    expect(screen.getByText(/BadRouter\) 33\/36 \(3 ohne Daten\)/)).toBeInTheDocument()
  })

  it('shows a running area with the step and progress of the run', () => {
    const run = {
      id: 'j',
      job_type: 'geodata.reconcile',
      task_key: 'geodata.reconcile',
      status: 'running',
      phase: 'dem_download',
      progress_current: 5,
      progress_total: 8,
      started_at: '2026-12-08T11:00:00Z',
    } as ActiveJob
    renderTable([makeArea({ state: 'working' })], { activeRun: run })
    const r = row('Region A')
    expect(within(r).getByText('läuft: Höhendaten 5/8')).toBeInTheDocument()
    expect(within(r).queryByRole('button', { name: 'Aktualisieren' })).not.toBeInTheDocument()
  })

  it('shows a waiting area and one that continues after a restart', () => {
    renderTable([
      makeArea({ state: 'pending', manual_requested: true }),
      makeArea({ id: 'region-b', label: 'Region B', state: 'pending', continues_at: 'coverage_build' }),
    ])
    expect(within(row('Region A')).getByText('wird in Kürze angewendet')).toBeInTheDocument()
    expect(
      within(row('Region B')).getByText('wird nach dem Neustart fortgesetzt bei Umgebungsdaten'),
    ).toBeInTheDocument()
  })

  it('shows a failed import with data present, the next attempt and "Erneut versuchen"', async () => {
    const h = renderTable([
      makeArea({
        state: 'failed',
        last_error: { code: 'osm.import.osm2pgsql_failed', step: 'osm_import' },
        next_attempt_at: '2026-12-09T12:00:00Z',
      }),
    ])
    const r = row('Region A')
    expect(
      within(r).getByText(
        'Fehlgeschlagen bei Kartendaten importieren: Import der Kartendaten fehlgeschlagen — Daten vorhanden',
      ),
    ).toBeInTheDocument()
    expect(within(r).getByText(/nächster automatischer Versuch/)).toBeInTheDocument()
    await userEvent.click(within(r).getByRole('button', { name: 'Erneut versuchen' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.anything(), 'retry')
  })

  it('offers "Neu importieren" for an adopted area whose import failed before adoption', () => {
    renderTable([makeArea({ state: 'failed', last_error: { code: 'failed_before_adoption', step: 'osm_import' } })])
    const r = row('Region A')
    expect(
      within(r).getByText(
        'Letzter Import fehlgeschlagen (Grund aus der Zeit vor dieser Version unbekannt) — Daten vorhanden',
      ),
    ).toBeInTheDocument()
    expect(within(r).getByRole('button', { name: 'Neu importieren' })).toBeInTheDocument()
    expect(within(r).queryByRole('button', { name: 'Erneut versuchen' })).not.toBeInTheDocument()
  })

  it('shows the attention states with their reasons', async () => {
    const h = renderTable([
      makeArea({
        state: 'attention',
        last_error: { code: 'source_too_old', params: { download_bytes: 4.9 * 1024 ** 3 } },
      }),
      makeArea({
        id: 'region-b',
        label: 'Region B',
        state: 'attention',
        last_error: { code: 'interrupted', step: 'osm_import' },
      }),
      makeArea({
        id: 'region-c',
        label: 'Region C',
        state: 'attention',
        last_error: {
          code: 'insufficient_disk',
          params: { missing: [{ volumes: ['osm', 'database'], bytes: 3 * 1024 ** 3 }] },
        },
      }),
      makeArea({
        id: 'region-d',
        label: 'Region D',
        state: 'attention',
        last_error: { code: 'timeout', params: { limit_seconds: 38 * 3600 } },
      }),
      makeArea({
        id: 'region-e',
        label: 'Region E',
        state: 'attention',
        last_error: { code: 'cancelled', step: 'dem_download' },
      }),
    ])
    expect(within(row('Region A')).getByText('Kartendatei zu alt für ein Update')).toBeInTheDocument()
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Neu laden (4,9 GB)' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.objectContaining({ id: 'region-a' }), 'redownload')
    expect(within(row('Region B')).getByText('Unterbrochen bei Kartendaten importieren')).toBeInTheDocument()
    expect(
      within(row('Region C')).getByText(
        'Nicht genug Speicherplatz: es fehlen 3 GB auf dem Laufwerk für Kartendaten und Datenbank',
      ),
    ).toBeInTheDocument()
    expect(
      within(row('Region D')).getByText(/^Zeitlimit \(38 h\) überschritten\. Erhöhe unter Aufgaben/),
    ).toBeInTheDocument()
    expect(within(row('Region E')).getByText('Abgebrochen bei Höhendaten')).toBeInTheDocument()
  })

  it('shows the age hint, automatic updates off, outdated derived data and the category subset', async () => {
    const h = renderTable([
      makeArea({
        auto_update: false,
        osm: { has_data: true, source_timestamp: '2026-04-21T00:00:00Z', generation: 1, last_import_failed: false },
        features: ['osm_data', 'coverage'],
        features_status: {
          coverage: {
            state: 'outdated',
            cells_present: 4,
            cells_empty: 0,
            cells_failed: 0,
            cells_total: 4,
            built_from_timestamp: '2026-04-21T00:00:00Z',
          },
        },
        categories: ['summits', 'passes'],
      }),
    ])
    const r = row('Region A')
    expect(within(r).getByText('Kartendaten 7 Monate alt, automatische Updates aus')).toBeInTheDocument()
    expect(within(r).getByText(/Routing-Daten basieren auf Kartendaten vom 21.04.2026/)).toBeInTheDocument()
    expect(within(r).getByText(/2 von 28 Kategorien/)).toBeInTheDocument()
    await userEvent.click(within(r).getByRole('button', { name: 'alle Kategorien' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.anything(), 'all_categories')
  })

  it('says automatic updates are off when the refresh schedule is disabled', () => {
    renderTable([makeArea()], { refreshEnabled: false })
    expect(screen.getByText('automatische Updates aus (Zeitplan ausgeschaltet)')).toBeInTheDocument()
  })

  it('warns when an update takes longer than the schedule leaves', () => {
    renderTable([makeArea({ update: { last_seconds: 3 * 86400, period_seconds: 86400 } })])
    expect(
      screen.getByText(
        'Update dauert ca. 3 Tage, länger als der Zeitplan (alle 24 h): wird etwa alle 6 Tage aktualisiert',
      ),
    ).toBeInTheDocument()
  })

  it('opens the row menu with its actions', async () => {
    const h = renderTable([makeArea({ features: ['osm_data', 'coverage'] })])
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    const menu = screen.getByRole('menu')
    expect(
      within(menu)
        .getAllByRole('menuitem')
        .map(i => i.textContent),
    ).toEqual([
      'Funktionen ändern',
      'Automatische Updates aus',
      'Abgeleitete Daten neu bauen',
      'Neu importieren',
      'Entfernen',
    ])
    await userEvent.click(within(menu).getByRole('menuitem', { name: 'Entfernen' }))
    expect(h.onDelete).toHaveBeenCalled()
    expect(screen.queryByRole('menu')).not.toBeInTheDocument()
  })

  it('shows a deleting area without actions other than the menu', () => {
    renderTable([makeArea({ state: 'deleting', requested_ops: ['delete'] })])
    const r = row('Region A')
    expect(within(r).getByText('wird entfernt')).toBeInTheDocument()
    expect(within(r).queryByRole('button', { name: 'Aktualisieren' })).not.toBeInTheDocument()
  })
})
