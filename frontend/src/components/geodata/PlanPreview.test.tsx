import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import PlanPreview, { summarizePlan } from './PlanPreview'
import { makePlan } from './geodataTestData'

const label = (id: string) => (id === 'region-b' ? 'Region B' : id)

describe('PlanPreview', () => {
  it('sums downloads, space, database growth and duration and lists the steps', () => {
    render(<PlanPreview plan={makePlan()} areaLabel={label} />)
    expect(
      screen.getByText(
        'Download 380 MB · Laufwerk +850 MB bleibend, +760 MB vorübergehend · Datenbank ca. +1,9 GB · 30 GB frei · ca. 25 min',
      ),
    ).toBeInTheDocument()
    expect(screen.getByText('Grobe Schätzung')).toBeInTheDocument()
    expect(screen.getByText('Kartendatei laden')).toBeInTheDocument()
    expect(screen.getByText('Höhendaten (18 Zellen)')).toBeInTheDocument()
  })

  it('names figures from earlier runs as such', () => {
    const plan = makePlan()
    for (const s of plan.areas[0].steps) s.basis = 'measured'
    render(<PlanPreview plan={plan} areaLabel={label} />)
    expect(screen.getByText('Schätzung aus bisherigen Läufen auf diesem Server')).toBeInTheDocument()
  })

  it('names the missing amount and offers the override when the plan does not fit', async () => {
    const onIgnore = vi.fn()
    const plan = makePlan({
      ok: false,
      totals: {
        download_bytes: 0,
        filesystems: [
          { volumes: ['osm', 'database'], need_bytes: 12 * 1024 ** 3, free_bytes: 2 * 1024 ** 3, ok: false },
        ],
        database_bytes: 0,
      },
    })
    render(<PlanPreview plan={plan} areaLabel={label} ignoreDisk={false} onIgnoreDiskChange={onIgnore} />)
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Nicht genug Platz auf dem Laufwerk für Kartendaten und Datenbank: es fehlen 10 GB (benötigt 12 GB, frei 2 GB).',
    )
    await userEvent.click(screen.getByLabelText(/Trotzdem starten/))
    expect(onIgnore).toHaveBeenCalledWith(true)
  })

  it('shows the long-run and re-download warnings', () => {
    const plan = makePlan({
      warnings: [
        { code: 'long_run', params: { id: 'region-b', seconds: 3 * 86400 } },
        { code: 'redownload_needed', params: { id: 'region-b', download_bytes: 4.9 * 1024 ** 3 } },
      ],
    })
    render(<PlanPreview plan={plan} areaLabel={label} />)
    expect(screen.getByText(/Region B: dauert ca. 3 Tage/)).toBeInTheDocument()
    expect(screen.getByText(/Region B: Kartendatei zu alt für ein Update — .* \(4,9 GB\)/)).toBeInTheDocument()
  })

  it('takes the largest transient need of one step, not the sum', () => {
    const s = summarizePlan(makePlan())
    expect(s.transientBytes).toBe(760 * 1024 * 1024)
    expect(s.seconds).toBe(1500)
    expect(s.rough).toBe(true)
  })
})
