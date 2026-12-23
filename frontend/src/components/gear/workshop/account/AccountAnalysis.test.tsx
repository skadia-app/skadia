import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { detailHead, detailProps } from '@/test/workshopDetailFixtures'
import { AccountAnalysis } from './AccountAnalysis'
import { row } from '@/test/workshopHomeFixtures'

const mocks = vi.hoisted(() => ({
  panel: vi.fn((_props: Record<string, unknown>) => null),
}))
vi.mock('../costs/WorkshopComparisons', () => ({
  WorkshopComparisons: (props: Record<string, unknown>) => mocks.panel(props),
}))

beforeEach(() => vi.clearAllMocks())

describe('AccountAnalysis', () => {
  it('compares the target and periods from the address', () => {
    const props = detailProps()
    props.links.search = new URLSearchParams('equipment=trail&secondFrom=2025-01-01&secondThrough=2025-12-31')
    const selection = { ...props.selection, range: { from: '2026-01-01', through: '2026-12-31' } }
    const rows = [row('gear', 'trail', 'Trail bike')]
    render(<AccountAnalysis head={detailHead} rows={rows} selection={selection as never} links={props.links} />)
    const panel = mocks.panel.mock.lastCall![0] as Record<string, unknown>
    expect(panel.rows).toBe(rows)
    expect(panel.query).toEqual({
      gear: 'trail',
      part: undefined,
      from: '2026-01-01',
      through: '2026-12-31',
      secondFrom: '2025-01-01',
      secondThrough: '2025-12-31',
      position: undefined,
    })
    ;(panel.onPositionClear as () => void)()
    expect(props.links.edit).toHaveBeenCalledWith({ position: null }, true)
  })

  it('says once that analyses need recorded gear instead of an empty comparison form', () => {
    const props = detailProps()
    render(<AccountAnalysis head={detailHead} rows={[]} selection={props.selection} links={props.links} empty />)
    expect(mocks.panel).not.toHaveBeenCalled()
    expect(
      screen.getByText(/once you have added gear or parts|sobald du Ausrüstung oder Teile erfasst hast/),
    ).toBeTruthy()
  })
})
