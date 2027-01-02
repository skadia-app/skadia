import '@testing-library/jest-dom/vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { GeoArea } from '@/api/geodata'
import type { ActiveJob } from '@/api/jobs'
import AreaTable, { type AreaTableProps } from './AreaTable'
import { ALL_CATEGORIES, makeArea, plannedChange } from './geodataTestData'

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

  it('distinguishes the current and previous map import and leaves older areas blank', () => {
    const osm = makeArea().osm
    renderTable([
      makeArea({
        state: 'working',
        osm: {
          ...osm,
          current_read: { reason: 'memory' },
          last_read: { reason: 'budget', needed_bytes: 3.5 * 1024 ** 3, available_bytes: 0 },
        },
      }),
      makeArea({ id: 'region-b', label: 'Region B' }),
    ])
    expect(row('Region A')).toHaveTextContent('Laufender Import im Arbeitsspeicher.')
    expect(row('Region A')).toHaveTextContent(
      'Letzter Importversuch über die Datenbank. Geschätzt 3,5 GB Arbeitsspeicher nötig, abzüglich Reserve 0 GB verfügbar.',
    )
    expect(row('Region B')).not.toHaveTextContent(/Import/)
  })

  it('explains a shortfall even when both sizes round to the same value', () => {
    const bytes = 3 * 1024 ** 3
    renderTable([
      makeArea({
        osm: { ...makeArea().osm, last_read: { reason: 'budget', needed_bytes: bytes, available_bytes: bytes - 1 } },
      }),
    ])
    expect(row('Region A')).toHaveTextContent(
      'Für die geschätzt nötigen 3 GB Arbeitsspeicher fehlten nach Abzug der Reserve 1 B.',
    )
  })

  it('explains an interrupted memory read before the retry and gives the limit advice once', () => {
    renderTable([
      makeArea({
        state: 'attention',
        last_error: { code: 'interrupted', step: 'osm_import' },
        osm: { ...makeArea().osm, last_read: { reason: 'memory' }, memory_interrupted: true },
      }),
    ])
    expect(row('Region A')).toHaveTextContent('Beim nächsten Versuch liest Skadia die Daten über die Datenbank ein.')
    expect(within(row('Region A')).getByText(/API-Container/)).toBeInTheDocument()
  })

  it('keeps the limit advice next to the interrupted read during a retry', () => {
    renderTable([
      makeArea({
        state: 'working',
        osm: {
          ...makeArea().osm,
          current_read: { reason: 'interrupted' },
          last_read: { reason: 'memory' },
          memory_interrupted: true,
        },
      }),
    ])
    const hints = within(row('Region A')).getAllByRole('listitem')
    expect(hints.map(hint => hint.textContent)).toEqual([
      expect.stringContaining('Das Einlesen im Arbeitsspeicher wurde zuvor unterbrochen.'),
      expect.stringContaining('API-Container'),
      'Letzter Importversuch im Arbeitsspeicher.',
    ])
  })

  it('explains the pending database retry after the admin clears the error', () => {
    renderTable([
      makeArea({ state: 'pending', last_error: null, osm: { ...makeArea().osm, memory_interrupted: true } }),
    ])
    expect(row('Region A')).toHaveTextContent('Das Einlesen im Arbeitsspeicher wurde unterbrochen.')
  })

  it('offers the existing reimport action for older content without changing the state', async () => {
    const osm = { ...makeArea().osm, older_content: true }
    const h = renderTable([
      makeArea({ osm }),
      makeArea({ id: 'region-b', label: 'Region B', state: 'working', osm }),
      makeArea({ id: 'region-c', label: 'Region C' }),
    ])
    const area = row('Region A')
    expect(area).toHaveTextContent('aktuell')
    expect(area).toHaveTextContent(/Kreisverkehre, gesperrte Wege, Plätze und Regeln für Fähren/)
    expect(row('Region B')).not.toHaveTextContent(/aktuellen Version/)
    expect(row('Region C')).not.toHaveTextContent(/aktuellen Version/)
    expect(h.onAction).not.toHaveBeenCalled()
    await userEvent.click(within(area).getByRole('button', { name: 'Neu importieren' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.objectContaining({ id: 'region-a' }), 'reimport')
  })

  it('offers the rebuild for routing data of an earlier version and starts nothing itself', async () => {
    const status = { state: 'ok' as const, cells_present: 4, cells_empty: 0, cells_failed: 0, cells_total: 4 }
    const features_status = { routing_badrouter: { ...status, cells_older_content: 4 } }
    const features = ['osm_data', 'routing_badrouter'] as GeoArea['features']
    const h = renderTable([
      makeArea({ features, features_status }),
      makeArea({ id: 'region-b', label: 'Region B', features, features_status: { routing_badrouter: status } }),
      makeArea({ id: 'region-c', label: 'Region C', features, features_status, state: 'working' }),
      makeArea({
        id: 'region-d',
        label: 'Region D',
        features,
        features_status,
        osm: { ...makeArea().osm, older_content: true },
      }),
    ])
    const area = row('Region A')
    expect(area).toHaveTextContent('aktuell')
    expect(area).toHaveTextContent(/mit einer früheren Version gebaut/)
    for (const other of ['Region B', 'Region C', 'Region D']) {
      expect(row(other)).not.toHaveTextContent(/mit einer früheren Version gebaut/)
    }
    expect(h.onAction).not.toHaveBeenCalled()
    await userEvent.click(within(area).getByRole('button', { name: 'Alle abgeleiteten Daten neu bauen' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.objectContaining({ id: 'region-a' }), 'rebuild')
  })

  describe('offline map', () => {
    const mapOnly = (overrides: Partial<GeoArea> = {}) =>
      makeArea({
        features: ['offline_map'],
        offline_detail: 13,
        osm: { has_data: false, source_timestamp: null, generation: 0, last_import_failed: false },
        features_status: {
          offline_map: { state: 'ok', cells_present: 4, cells_empty: 0, cells_failed: 0, cells_total: 4 },
        },
        ...overrides,
      })

    it('shows the detail level and the cells of the offline map', () => {
      renderTable([mapOnly()])
      const r = row('Region A')
      expect(within(r).getByText('Offline')).toBeInTheDocument()
      expect(within(r).getByText(/Offline-Karte \(Stufe 13\) 4\/4/)).toBeInTheDocument()
    })

    it('offers the update for a map-only area and asks for it by area', async () => {
      const h = renderTable([mapOnly()])
      await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Aktualisieren' }))
      expect(h.onAction).toHaveBeenCalledWith(expect.objectContaining({ id: 'region-a' }), 'refresh')
    })

    it('offers no update for an area without map data and without the offline map', () => {
      renderTable([
        makeArea({
          features: ['elevation'],
          osm: { has_data: false, source_timestamp: null, generation: 0, last_import_failed: false },
        }),
      ])
      expect(within(row('Region A')).queryByRole('button', { name: 'Aktualisieren' })).not.toBeInTheDocument()
    })

    it('names the newest cell error of a failed offline map', () => {
      renderTable([
        mapOnly({
          features_status: {
            offline_map: {
              state: 'failed',
              cells_present: 3,
              cells_empty: 0,
              cells_failed: 1,
              cells_total: 4,
              error: { code: 'upstream_unavailable', params: null, at: '2026-12-08T10:00:00Z' },
            },
          },
        }),
      ])
      const r = row('Region A')
      expect(within(r).getByText(/Offline-Karte \(Stufe 13\) 3\/4 \(1 fehlgeschlagen\)/)).toBeInTheDocument()
      expect(
        within(r).getByText(/^Offline-Karte: Die Quelle der Kartenkacheln war nicht erreichbar/),
      ).toBeInTheDocument()
    })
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
    expect(
      within(r).getByText(/Routing-Daten sind veraltet, weil sich die Eingaben geändert haben/),
    ).toBeInTheDocument()
    expect(within(r).queryByText(/Kartendaten vom/)).not.toBeInTheDocument()
    expect(within(r).getByText(/2 von 28 Kategorien/)).toBeInTheDocument()
    await userEvent.click(within(r).getByRole('button', { name: 'alle Kategorien' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.anything(), 'all_categories')
  })

  it('names the outdated cells of a feature instead of the bare state', async () => {
    const h = renderTable([
      makeArea({
        state: 'attention',
        features: ['osm_data', 'elevation', 'coverage', 'routing_badrouter'],
        features_status: {
          routing_badrouter: {
            state: 'outdated',
            cells_present: 33,
            cells_empty: 0,
            cells_failed: 0,
            cells_total: 33,
            cells_outdated: 12,
            built_from_timestamp: '2026-11-01T00:00:00Z',
          },
          coverage: {
            state: 'ok',
            cells_present: 33,
            cells_empty: 0,
            cells_failed: 0,
            cells_total: 33,
            cells_outdated: 0,
          },
        },
      }),
    ])
    const r = row('Region A')
    expect(within(r).getByText(/BadRouter\) 33\/33 \(12 veraltet\)$/)).toBeInTheDocument()
    expect(within(r).queryByText(/\(12 veraltet\) veraltet/)).not.toBeInTheDocument()
    expect(within(r).getByText(/Umgebungsdaten 33\/33$/)).toBeInTheDocument()
    expect(within(r).getByText(/Routing-Daten basieren auf Kartendaten vom 01.11.2026/)).toBeInTheDocument()
    // The hint offers rebuilding only what is outdated, not the full rebuild.
    await userEvent.click(within(r).getByRole('button', { name: 'Nur veraltete Zellen neu bauen' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.objectContaining({ id: 'region-a' }), 'rebuild_outdated')
  })

  it('offers rebuilding the outdated cells in the menu only while there are any, apart from the full rebuild', async () => {
    const outdatedArea = makeArea({
      features: ['osm_data', 'routing_brouter', 'coverage'],
      features_status: {
        routing_brouter: {
          state: 'outdated',
          cells_present: 4,
          cells_empty: 0,
          cells_failed: 0,
          cells_total: 4,
          cells_outdated: 3,
        },
        coverage: { state: 'ok', cells_present: 4, cells_empty: 0, cells_failed: 0, cells_total: 4, cells_outdated: 2 },
      },
    })
    const h = renderTable([outdatedArea])
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    const items = within(screen.getByRole('menu'))
      .getAllByRole('menuitem')
      .map(i => i.textContent)
    expect(items).toContain('Nur veraltete Zellen neu bauen (5)')
    expect(items).toContain('Alle abgeleiteten Daten neu bauen')
    expect(items.indexOf('Nur veraltete Zellen neu bauen (5)')).toBeLessThan(
      items.indexOf('Alle abgeleiteten Daten neu bauen'),
    )
    await userEvent.click(screen.getByRole('menuitem', { name: 'Nur veraltete Zellen neu bauen (5)' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.objectContaining({ id: 'region-a' }), 'rebuild_outdated')
  })

  it('disables rebuilding the outdated cells while the request waits or the area is worked on', async () => {
    const status = {
      state: 'outdated' as const,
      cells_present: 4,
      cells_empty: 0,
      cells_failed: 0,
      cells_total: 4,
    }
    renderTable([
      makeArea({
        features: ['osm_data', 'coverage'],
        state: 'pending',
        requested_ops: ['rebuild_outdated'],
        features_status: { coverage: status },
      }),
    ])
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    // Without counts the label names no number.
    expect(screen.getByRole('menuitem', { name: 'Nur veraltete Zellen neu bauen' })).toHaveAttribute('data-disabled')
  })

  it('says automatic updates are off when the refresh schedule is disabled', () => {
    renderTable([makeArea()], { refreshEnabled: false })
    expect(screen.getByText('automatische Updates aus (Zeitplan ausgeschaltet)')).toBeInTheDocument()
  })

  it('says automatic updates are off when the server reports no refresh period', async () => {
    const onOpenTasks = vi.fn()
    renderTable([makeArea({ update: { last_seconds: 1200, period_seconds: null } })], { onOpenTasks })
    expect(screen.getByText('automatische Updates aus (Zeitplan ausgeschaltet)')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'ändern unter Aufgaben' }))
    expect(onOpenTasks).toHaveBeenCalled()
  })

  it('appends "Daten vorhanden" only to failures of the map data', () => {
    renderTable([
      makeArea({ state: 'failed', last_error: { code: 'cells_failed', params: { failed: 2 }, step: 'dem_download' } }),
      makeArea({
        id: 'region-b',
        label: 'Region B',
        state: 'failed',
        last_error: { code: 'source_fetch_failed', step: 'source_fetch' },
      }),
    ])
    expect(within(row('Region A')).getByText(/^Fehlgeschlagen bei Höhendaten: 2 Zellen/)).not.toHaveTextContent(
      'Daten vorhanden',
    )
    expect(within(row('Region B')).getByText(/— Daten vorhanden$/)).toBeInTheDocument()
  })

  it('shows the next attempt of a cancelled area and that space is checked again', () => {
    renderTable([
      makeArea({
        state: 'attention',
        last_error: { code: 'cancelled', step: 'osm_import' },
        next_attempt_at: '2026-12-09T12:00:00Z',
      }),
      makeArea({
        id: 'region-b',
        label: 'Region B',
        state: 'attention',
        last_error: { code: 'insufficient_disk', params: { missing: [{ volumes: ['osm'], bytes: 1024 ** 3 }] } },
        next_attempt_at: '2026-12-09T12:00:00Z',
      }),
    ])
    expect(within(row('Region A')).getByText(/nächster automatischer Versuch/)).toBeInTheDocument()
    expect(
      within(row('Region B')).getByText('Der Speicherplatz wird bei jedem automatischen Versuch erneut geprüft.'),
    ).toBeInTheDocument()
  })

  it('links a timeout to the time limit under Aufgaben', async () => {
    const onOpenTasks = vi.fn()
    renderTable([makeArea({ state: 'attention', last_error: { code: 'timeout', params: { limit_seconds: 3600 } } })], {
      onOpenTasks,
    })
    await userEvent.click(screen.getByRole('button', { name: 'ändern unter Aufgaben' }))
    expect(onOpenTasks).toHaveBeenCalled()
  })

  it('hides the category hint when the stored list holds every category', () => {
    renderTable([makeArea({ categories: [...ALL_CATEGORIES] })])
    expect(screen.queryByText(/von 28 Kategorien/)).not.toBeInTheDocument()
  })

  it('offers cancelling a running area', async () => {
    const h = renderTable([makeArea({ state: 'working', working_job_id: 'job-1' })])
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Abbrechen' }))
    expect(h.onAction).toHaveBeenCalledWith(expect.anything(), 'cancel')
  })

  it('blocks every row action while actions are disabled', () => {
    renderTable([makeArea()], { actionsDisabled: true })
    expect(within(row('Region A')).getByRole('button', { name: 'Aktualisieren' })).toBeDisabled()
    expect(within(row('Region A')).getByRole('button', { name: 'Weitere Aktionen für Region A' })).toBeDisabled()
  })

  it('announces a state change of a row', () => {
    const handlers = { onAction: vi.fn(), onEdit: vi.fn(), onToggleAutoUpdate: vi.fn(), onDelete: vi.fn() }
    const { rerender } = render(
      <AreaTable areas={[makeArea({ state: 'working' })]} refreshEnabled now={NOW} {...handlers} />,
    )
    expect(screen.getByRole('status')).toHaveTextContent('')
    rerender(<AreaTable areas={[makeArea({ state: 'ok' })]} refreshEnabled now={NOW} {...handlers} />)
    expect(screen.getByRole('status')).toHaveTextContent('Region A: aktuell')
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
      'Alle abgeleiteten Daten neu bauen',
      'Neu importieren',
      'Entfernen',
    ])
    await userEvent.click(within(menu).getByRole('menuitem', { name: 'Entfernen' }))
    expect(h.onDelete).toHaveBeenCalled()
    expect(screen.queryByRole('menu')).not.toBeInTheDocument()
  })

  it('opens the row menu from the keyboard and returns the focus', async () => {
    renderTable([makeArea()])
    const trigger = screen.getByRole('button', { name: 'Weitere Aktionen für Region A' })
    trigger.focus()
    await userEvent.keyboard('{Enter}')
    expect(screen.getByRole('menu')).toBeInTheDocument()
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('menu')).not.toBeInTheDocument()
    expect(trigger).toHaveFocus()
  })

  it('shows a deleting area without actions other than the menu', () => {
    renderTable([makeArea({ state: 'deleting', requested_ops: ['delete'] })])
    const r = row('Region A')
    expect(within(r).getByText('wird entfernt')).toBeInTheDocument()
    expect(within(r).queryByRole('button', { name: 'Aktualisieren' })).not.toBeInTheDocument()
  })

  it('offers to plan a change from the row menu', async () => {
    const onPlanChange = vi.fn()
    renderTable([makeArea()], { onPlanChange })
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    const menu = screen.getByRole('menu')
    expect(
      within(menu)
        .getAllByRole('menuitem')
        .map(i => i.textContent),
    ).toEqual(['Funktionen ändern', 'Automatische Updates aus', 'Änderung planen …', 'Neu importieren', 'Entfernen'])
    await userEvent.click(within(menu).getByRole('menuitem', { name: 'Änderung planen …' }))
    expect(onPlanChange).toHaveBeenCalledWith(expect.objectContaining({ id: 'region-a' }))
  })

  it('lists the planned changes of a row, earliest first, and discards one', async () => {
    const onDiscardPlannedChange = vi.fn()
    const removal = plannedChange({ id: 'later', run_at: '2027-08-31T22:00:00Z', remove_features: [], delete: true })
    const change = plannedChange()
    renderTable(
      [
        makeArea({
          planned_changes: [
            removal,
            change,
            plannedChange({ id: 'auto', run_at: '2027-07-31T22:00:00Z', remove_features: [], auto_update: true }),
          ],
        }),
      ],
      { onDiscardPlannedChange, timeZone: 'Europe/Berlin', now: new Date('2027-03-01T12:00:00Z') },
    )
    const list = within(row('Region A')).getByRole('list', { name: 'Geplante Änderungen' })
    expect(
      within(list)
        .getAllByRole('listitem')
        .map(li => li.textContent),
    ).toEqual([
      'ab 15.07.: Routenplanung (BRouter) entfernen Verwerfen',
      'ab 01.08.: automatische Updates einschalten Verwerfen',
      'ab 01.09.: Gebiet entfernen Verwerfen',
    ])
    await userEvent.click(within(list).getByRole('button', { name: 'Geplante Änderung ab 15.07. verwerfen' }))
    expect(onDiscardPlannedChange).toHaveBeenCalledWith(expect.objectContaining({ id: 'region-a' }), change)
  })

  it('orders planned changes by their instant, not by the text of the time', () => {
    // Planned in different offsets: the text order would put the later one first.
    const early = plannedChange({ id: 'early', run_at: '2027-07-15T00:00:00+02:00', date: '2027-07-15' })
    const late = plannedChange({
      id: 'late',
      run_at: '2027-07-14T23:30:00-01:00',
      date: '2027-07-14',
      timezone: 'Atlantic/Azores',
      remove_features: [],
      delete: true,
    })
    renderTable([makeArea({ planned_changes: [late, early] })], {
      timeZone: 'Europe/Berlin',
      now: new Date('2027-03-01T12:00:00Z'),
    })
    const list = within(row('Region A')).getByRole('list', { name: 'Geplante Änderungen' })
    expect(
      within(list)
        .getAllByRole('listitem')
        .map(li => li.textContent),
    ).toEqual(['ab 15.07.: Routenplanung (BRouter) entfernen', 'ab 14.07.: Gebiet entfernen'])
  })

  it('shows the planned day as planned, in the zone it was planned in', () => {
    // Planned for 15.07. in Berlin; the tasks zone changed to New York since.
    const change = plannedChange({ run_at: '2027-07-14T22:00:00Z', date: '2027-07-15', timezone: 'Europe/Berlin' })
    renderTable([makeArea({ planned_changes: [change] })], {
      timeZone: 'America/New_York',
      now: new Date('2027-03-01T12:00:00Z'),
    })
    expect(within(row('Region A')).getByRole('list', { name: 'Geplante Änderungen' })).toHaveTextContent(
      'ab 15.07.: Routenplanung (BRouter) entfernen',
    )
  })

  it('says that a change whose day has begun waits to run', () => {
    renderTable([makeArea({ planned_changes: [plannedChange({ date: '2027-07-15' })] })], {
      timeZone: 'Europe/Berlin',
      now: new Date('2027-07-16T08:00:00Z'),
    })
    expect(within(row('Region A')).getByRole('list', { name: 'Geplante Änderungen' })).toHaveTextContent(
      'ab 15.07.: Routenplanung (BRouter) entfernen – wartet auf Ausführung',
    )
  })

  it('lists planned changes without the discard action when none is given', () => {
    renderTable([makeArea({ planned_changes: [plannedChange()] })], { timeZone: 'Europe/Berlin' })
    const list = within(row('Region A')).getByRole('list', { name: 'Geplante Änderungen' })
    expect(within(list).queryByRole('button')).not.toBeInTheDocument()
  })
})
