import { act, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { GarminImportPanel } from './GarminImportPanel'

const archive = vi.hoisted(() => ({ onImporting: () => {} }))
vi.mock('@/components/garmin/GarminConnectionPanel', () => ({ GarminConnectionPanel: () => null }))
vi.mock('./ExportImportPanel', () => ({
  ExportImportPanel: ({ onImporting }: { onImporting: () => void }) => {
    archive.onImporting = onImporting
    return <p>archive</p>
  },
}))

it('keeps the archive import mounted and shows it once one runs', () => {
  render(<GarminImportPanel pathImportEnabled={false} capsLoading={false} />)
  const toggle = screen.getByRole('button', { name: /Aus Export-Archiv importieren/ })
  expect(toggle).toHaveAttribute('aria-expanded', 'false')
  expect(screen.getByText('archive').parentElement).toHaveClass('hidden')
  act(() => archive.onImporting())
  expect(toggle).toHaveAttribute('aria-expanded', 'true')
  expect(screen.getByText('archive').parentElement).not.toHaveClass('hidden')
})

it('names what only the archive has before it is opened', () => {
  render(<GarminImportPanel pathImportEnabled={false} capsLoading={false} />)
  expect(screen.getByText(/^Nur im Archiv: .*Trainingsbereitschaft, Blutdruck.* Pulskurven, die älter/)).toBeVisible()
})
