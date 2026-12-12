import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import PlanPreview, { planHasOffline, summarizePlan } from './PlanPreview'
import { makePlan, planFilesystem } from './geodataTestData'

const label = (id: string) => (id === 'region-b' ? 'Region B' : id)

describe('PlanPreview', () => {
  it('sums downloads, space, database growth and duration and lists the steps', () => {
    render(<PlanPreview plan={makePlan()} areaLabel={label} />)
    expect(
      screen.getByText(
        'Download 380 MB · Laufwerk +850 MB bleibend · +760 MB vorübergehend · Datenbank ca. +1,9 GB · 30 GB frei · ca. 30 min',
      ),
    ).toBeInTheDocument()
    expect(screen.getByText('Grobe Schätzung')).toBeInTheDocument()
    expect(screen.getByText('Kartendatei laden')).toBeInTheDocument()
    expect(screen.getByText('Höhendaten (18 Zellen)')).toBeInTheDocument()
  })

  it.each([
    [0, 100, '+100 MB vorübergehend'],
    [-20, 80, 'Laufwerk −20 MB bleibend · +80 MB vorübergehend'],
    [100, 0, 'Laufwerk +100 MB bleibend'],
  ] as const)('handles a disk change of %i MB and a peak of %i MB', (persistent, transient, expected) => {
    const plan = makePlan()
    plan.areas[0].steps = [
      {
        step: 'source_fetch',
        basis: 'measured',
        volumes: [{ name: 'osm', persistent: persistent * 1024 ** 2, transient: transient * 1024 ** 2 }],
      },
    ]
    const { container } = render(<PlanPreview plan={plan} areaLabel={label} />)
    expect(container).toHaveTextContent(expected)
    expect(container).not.toHaveTextContent('+—')
  })

  it('keeps the net disk delta unknown when a replacement lacks a size', () => {
    const plan = makePlan()
    plan.areas[0].steps[0].volumes = [{ name: 'osm', persistent: 0, persistent_unknown: true, transient: 1024 }]
    plan.warnings = [{ code: 'size_unknown', params: { source: 'region-b', replacement: true } }]
    expect(summarizePlan(plan).persistentBytes).toBeNull()
    const { container } = render(<PlanPreview plan={plan} areaLabel={label} />)
    expect(container).toHaveTextContent('Dauerhafte Speicheränderung unbekannt')
    expect(container).toHaveTextContent('Die Größe der neuen Kartendatei für Region B ist unbekannt.')
    expect(container).not.toHaveTextContent('bleibend')
  })

  it('lists the sources of a rectangle with download size or presence, and the rectangle warnings', () => {
    const plan = makePlan()
    plan.areas[0].id = 'new-1'
    plan.areas[0].steps.splice(1, 0, {
      step: 'osm_extract',
      volumes: [{ name: 'osm', persistent: 10 * 1024 ** 2, transient: 10 * 1024 ** 2 }],
      seconds: 60,
      basis: 'default',
    })
    plan.areas[0].sources = [
      { id: 'region-b-north', label: 'Region B North', state: 'known', download_bytes: 380 * 1024 * 1024 },
      { id: 'austria', label: 'Österreich', state: 'present', download_bytes: 0 },
      { id: 'region-x', label: 'Region X', state: 'known' },
    ]
    plan.warnings = [
      { code: 'outside_coverage', params: { area: 'new-1' } },
      { code: 'approximate_border', params: { area: 'new-1', a: 'AT', b: 'IT' } },
      { code: 'inside_area', params: { area: 'new-1', inside: 'region-b' } },
    ]
    render(
      <PlanPreview
        plan={plan}
        areaLabel={id => (id === 'new-1' ? 'Dolomiten' : label(id))}
        sourceName={src => (src.id === 'austria' ? 'Österreich' : src.label)}
      />,
    )
    expect(screen.getByText('Ausschnitt erstellen')).toBeInTheDocument()
    expect(
      screen.getByText(
        'Quellen: Region B North (vollständiger Download 380 MB), Österreich (vorhanden · bleibt unverändert) und Region X (vollständiger Download, Größe unbekannt)',
      ),
    ).toBeInTheDocument()
    expect(screen.getByText(/Teile des Ausschnitts liegen außerhalb der verfügbaren Kartendaten/)).toBeInTheDocument()
    expect(screen.getByText(/Ländergrenze zwischen Österreich und Italien ist nur näherungsweise/)).toBeInTheDocument()
    expect(screen.getByText(/vollständig in Region B;/)).toBeInTheDocument()
  })

  it('names figures from earlier runs as such', () => {
    const plan = makePlan()
    plan.areas[0].basis = 'measured'
    render(<PlanPreview plan={plan} areaLabel={label} />)
    expect(screen.getByText('Schätzung aus bisherigen Läufen auf diesem Server')).toBeInTheDocument()
  })

  it('names the shortfall the backend computed with margin and reserve and offers the override', async () => {
    const onIgnore = vi.fn()
    const plan = makePlan({
      ok: false,
      totals: {
        download_bytes: 0,
        // The need alone fits; margin and reserve make the check fail.
        filesystems: [
          planFilesystem({
            volumes: ['osm', 'database'],
            need_bytes: 20 * 1024 ** 3,
            free_bytes: 25 * 1024 ** 3,
            missing_bytes: 7 * 1024 ** 3,
            ok: false,
          }),
        ],
        database_bytes: 0,
      },
    })
    render(<PlanPreview plan={plan} areaLabel={label} ignoreDisk={false} onIgnoreDiskChange={onIgnore} />)
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Nicht genug Platz auf dem Laufwerk für Kartendaten und Datenbank: es fehlen 7 GB (frei 25 GB; gerechnet mit Sicherheitsreserve).',
    )
    await userEvent.click(screen.getByLabelText(/Trotzdem starten/))
    expect(onIgnore).toHaveBeenCalledWith(true)
  })

  it('names no amount when the backend reports no shortfall', () => {
    const plan = makePlan({
      ok: false,
      totals: {
        download_bytes: 0,
        filesystems: [planFilesystem({ volumes: ['osm'], free_bytes: 2 * 1024 ** 3, ok: false, missing_bytes: 0 })],
        database_bytes: 0,
      },
    })
    render(<PlanPreview plan={plan} areaLabel={label} />)
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Nicht genug Platz auf dem Laufwerk für Kartendaten (frei 2 GB; gerechnet mit Sicherheitsreserve).',
    )
    expect(screen.getByRole('alert')).not.toHaveTextContent('—')
  })

  it('marks conditional steps and names the space a removal frees', () => {
    const plan = makePlan({
      areas: [
        {
          id: 'region-b',
          seconds: 600,
          basis: 'measured',
          steps: [
            { step: 'source_fetch', volumes: [], seconds: 60, basis: 'measured' },
            { step: 'osm_import', volumes: [], seconds: 500, basis: 'measured', conditional: true },
            { step: 'source_remove', volumes: [], basis: 'measured', freed_bytes: 3 * 1024 ** 3 },
          ],
        },
      ],
    })
    render(<PlanPreview plan={plan} areaLabel={label} />)
    expect(screen.getByText(/gibt 3 GB frei/)).toBeInTheDocument()
    expect(screen.getByText('(nur wenn neue Daten)')).toBeInTheDocument()
    expect(screen.getByText(/die Angaben sind eine obere Schätzung/)).toBeInTheDocument()
  })

  it('shows the long-run and re-download warnings', () => {
    const plan = makePlan({
      warnings: [
        { code: 'long_run', params: { area: 'region-b', seconds: 3 * 86400 } },
        {
          code: 'redownload_needed',
          params: { area: 'region-b', source: 'region-b', download_bytes: 4.9 * 1024 ** 3 },
        },
      ],
    })
    render(<PlanPreview plan={plan} areaLabel={label} />)
    expect(screen.getByText(/Region B: dauert ca. 3 Tage/)).toBeInTheDocument()
    expect(screen.getByText(/Region B: Kartendatei zu alt für ein Update — .* \(4,9 GB\)/)).toBeInTheDocument()
  })

  it('takes the largest transient need of one step and the area duration estimate', () => {
    const s = summarizePlan(makePlan())
    expect(s.transientBytes).toBe(760 * 1024 * 1024)
    // The area estimate, not the sum of the step figures (1500).
    expect(s.seconds).toBe(1800)
    expect(s.rough).toBe(true)
  })
  describe('offline map', () => {
    const offlineOnly = () =>
      makePlan({
        areas: [
          {
            id: 'region-b',
            steps: [],
            seconds: 0,
            basis: 'measured',
            offline: {
              max_zoom: 13,
              bytes: 1_800_000_000,
              by_zoom: { '13': 1_800_000_000 },
              cells: 1,
              local_cells: 0,
              download_bytes: 900 * 1024 ** 2,
              seconds: 60,
              build: '20261207',
              basis: 'measured',
            },
          },
        ],
        totals: {
          download_bytes: 900 * 1024 ** 2,
          filesystems: [planFilesystem({ volumes: ['offline_map'] })],
          database_bytes: 0,
        },
      })

    it('shows the cells, the download and the build of an area that has no steps', () => {
      render(<PlanPreview plan={offlineOnly()} areaLabel={label} />)
      expect(screen.getByText('Offline-Karte: 1 Zelle · Download 900 MB · aus Stand 07.12.2026')).toBeInTheDocument()
      expect(screen.queryByText('Keine Arbeit nötig.')).not.toBeInTheDocument()
      expect(screen.getByText(/^Download 900 MB/)).toBeInTheDocument()
    })

    it('breaks down the shared overview and distinguishes reuse from missing estimates', () => {
      const plan = offlineOnly()
      const offline = plan.areas[0].offline!
      offline.overview_download_bytes = 700 * 1024 ** 2
      const { rerender } = render(<PlanPreview plan={plan} areaLabel={label} />)
      expect(screen.getByText(/davon 700 MB für die Übersichtskarte/)).toBeInTheDocument()
      offline.download_bytes = 0
      offline.local_cells = 1
      offline.overview_download_bytes = 0
      plan.totals.download_bytes = 0
      rerender(<PlanPreview plan={plan} areaLabel={label} />)
      expect(screen.getByText(/kein Download nötig/)).toBeInTheDocument()
      offline.by_zoom = null
      rerender(<PlanPreview plan={plan} areaLabel={label} />)
      expect(screen.queryByText(/kein Download nötig/)).not.toBeInTheDocument()
    })

    it('shows an offline line below the steps of an area that has both', () => {
      const plan = makePlan()
      plan.areas[0].offline = {
        max_zoom: 12,
        bytes: 1,
        by_zoom: null,
        cells: 3,
        local_cells: 2,
        download_bytes: 0,
        seconds: 0,
        build: '',
        basis: 'measured',
      }
      render(<PlanPreview plan={plan} areaLabel={label} />)
      expect(screen.getByText('Kartendatei laden')).toBeInTheDocument()
      expect(screen.getByText('Offline-Karte: 3 Zellen · davon 2 lokal')).toBeInTheDocument()
    })

    it('says the offline map is removed', () => {
      const plan = offlineOnly()
      plan.areas[0].offline = {
        ...(plan.areas[0].offline as NonNullable<(typeof plan.areas)[0]['offline']>),
        max_zoom: 0,
        bytes: 0,
        by_zoom: null,
        download_bytes: 0,
        build: '',
        cells: 2,
      }
      render(<PlanPreview plan={plan} areaLabel={label} />)
      expect(screen.getByText('Offline-Karte wird entfernt: 2 Zellen betroffen')).toBeInTheDocument()
    })

    it('knows which areas carry offline work', () => {
      expect(planHasOffline(offlineOnly(), 'region-b')).toBe(true)
      expect(planHasOffline(offlineOnly(), 'region-c')).toBe(false)
      expect(planHasOffline(makePlan(), 'region-b')).toBe(false)
      expect(planHasOffline(undefined, 'region-b')).toBe(false)
    })
  })
})
