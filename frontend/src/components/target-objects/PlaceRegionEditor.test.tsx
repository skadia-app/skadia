import { fireEvent, render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { describe, expect, it, vi } from 'vitest'
import PlaceRegionEditor from './PlaceRegionEditor'
import '@/i18n/i18n'

vi.mock('./VisibilityAccessField', () => ({
  default: ({ visibility }: { visibility: string }) => (
    <div data-testid="visibility-field">Sichtbarkeit: {visibility}</div>
  ),
}))

describe('PlaceRegionEditor geometry validation', () => {
  it('rejects non-point geometry for places before submit', () => {
    const onSubmit = vi.fn()
    render(<PlaceRegionEditor mode="place" onSubmit={onSubmit} />)

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Treffpunkt' } })
    fireEvent.change(screen.getByLabelText('Geometrie'), {
      target: {
        value: '{ "type": "Polygon", "coordinates": [[[10,47],[11,47],[11,48],[10,48],[10,47]]] }',
      },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Ort speichern' }))

    expect(screen.getByText('Orte müssen als GeoJSON Point gespeichert werden.')).toBeInTheDocument()
    expect(onSubmit).not.toHaveBeenCalled()
  })

  it('converts polygon input to multipolygon for regions intentionally', () => {
    const onSubmit = vi.fn()
    render(<PlaceRegionEditor mode="region" onSubmit={onSubmit} />)

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Bereich' } })
    fireEvent.change(screen.getByLabelText('Geometrie'), {
      target: {
        value: '{ "type": "Polygon", "coordinates": [[[10,47],[11,47],[11,48],[10,48],[10,47]]] }',
      },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Bereich speichern' }))

    expect(onSubmit.mock.calls[0][0]).toEqual(
      expect.objectContaining({
        mode: 'region',
        geometry: {
          type: 'MultiPolygon',
          coordinates: [
            [
              [
                [10, 47],
                [11, 47],
                [11, 48],
                [10, 48],
                [10, 47],
              ],
            ],
          ],
        },
      }),
    )
  })

  it('rejects point geometry for regions before submit', () => {
    const onSubmit = vi.fn()
    render(<PlaceRegionEditor mode="region" onSubmit={onSubmit} />)

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Bereich' } })
    fireEvent.change(screen.getByLabelText('Geometrie'), {
      target: { value: '{ "type": "Point", "coordinates": [10,47] }' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Bereich speichern' }))

    expect(
      screen.getByText('Bereiche müssen als GeoJSON Polygon oder MultiPolygon gespeichert werden.'),
    ).toBeInTheDocument()
    expect(onSubmit).not.toHaveBeenCalled()
  })
})

describe('PlaceRegionEditor for an existing object', () => {
  const initialValue = {
    name: 'Treffpunkt',
    kind: 'poi' as const,
    geometry: { type: 'Point' as const, coordinates: [10, 47] as [number, number] },
    visibility: 'public' as const,
    access_scope_id: null,
  }

  it('reports only the fields that changed', () => {
    const onSubmit = vi.fn()
    const { rerender } = render(<PlaceRegionEditor mode="place" initialValue={initialValue} onSubmit={onSubmit} />)
    const save = () => fireEvent.click(screen.getByRole('button', { name: 'Ort speichern' }))

    save()
    expect(onSubmit).toHaveBeenLastCalledWith(expect.objectContaining({ name: 'Treffpunkt' }), {})

    // Loading the object again does not turn the old values into changes.
    rerender(
      <PlaceRegionEditor mode="place" initialValue={{ ...initialValue, name: 'Neuer Name' }} onSubmit={onSubmit} />,
    )
    fireEvent.change(screen.getByLabelText('Geometrie'), {
      target: { value: '{ "type": "Point", "coordinates": [10, 48] }' },
    })
    save()
    expect(onSubmit).toHaveBeenLastCalledWith(expect.anything(), {
      geometry: { type: 'Point', coordinates: [10, 48] },
    })
  })

  it('shows only the fields the user may change', () => {
    const show = (fields: { metadata: boolean; geometry: boolean; visibility: boolean }) => {
      const { unmount } = render(
        <PlaceRegionEditor mode="place" initialValue={initialValue} fields={fields} onSubmit={vi.fn()} />,
      )
      const shown = [
        screen.queryByLabelText('Name'),
        screen.queryByLabelText('Geometrie'),
        screen.queryByTestId('visibility-field'),
      ].map(Boolean)
      unmount()
      return shown
    }
    expect(show({ metadata: true, geometry: false, visibility: false })).toEqual([true, false, false])
    expect(show({ metadata: false, geometry: true, visibility: false })).toEqual([false, true, false])
    expect(show({ metadata: false, geometry: false, visibility: true })).toEqual([false, false, true])
  })
})
