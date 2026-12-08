import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import PlanPreview, { summarizePlan } from './PlanPreview'
import { makePlan, planFilesystem } from './geodataTestData'

const label = (id: string) => (id === 'region-b' ? 'Region B' : id)

describe('PlanPreview', () => {
  it('sums downloads, space, database growth and duration and lists the steps', () => {
    render(<PlanPreview plan={makePlan()} areaLabel={label} />)
    expect(
      screen.getByText(
        'Download 380 MB · Laufwerk +850 MB bleibend, +760 MB vorübergehend · Datenbank ca. +1,9 GB · 30 GB frei · ca. 30 min',
      ),
    ).toBeInTheDocument()
    expect(screen.getByText('Grobe Schätzung')).toBeInTheDocument()
    expect(screen.getByText('Kartendatei laden')).toBeInTheDocument()
    expect(screen.getByText('Höhendaten (18 Zellen)')).toBeInTheDocument()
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
})
