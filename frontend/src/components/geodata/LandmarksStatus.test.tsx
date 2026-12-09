import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import LandmarksStatus from './LandmarksStatus'

describe('LandmarksStatus', () => {
  it('shows nothing without landmark data', () => {
    const { container } = render(<LandmarksStatus landmarks={null} />)
    expect(container).toBeEmptyDOMElement()
    render(<LandmarksStatus landmarks={undefined} />)
    expect(screen.queryByTestId('landmarks-status')).not.toBeInTheDocument()
  })

  it('shows current landmark data with the time it was computed', () => {
    render(<LandmarksStatus landmarks={{ state: 'present', outdated: false, built_at: '2026-12-08T02:30:00Z' }} />)
    expect(screen.getByTestId('landmarks-status')).toHaveTextContent(/^Routing-Landmarken: aktuell, berechnet am /)
  })

  it('says that outdated landmark data waits for the maintenance window', () => {
    render(<LandmarksStatus landmarks={{ state: 'present', outdated: true, built_at: '2026-11-08T02:30:00Z' }} />)
    expect(screen.getByTestId('landmarks-status')).toHaveTextContent(
      'Routing-Landmarken: veraltet, weil sich Routing-Daten geändert haben. Ein automatischer Lauf im Wartungsfenster berechnet sie neu.',
    )
  })

  it('shows a failure translated, with the failures in a row and the next attempt, never the English message', () => {
    render(
      <LandmarksStatus
        landmarks={{
          state: 'failed',
          outdated: true,
          error: {
            code: 'routing_landmarks_failed',
            params: { failures: 3 },
            message: 'landmark preprocessing: out of memory',
            step: 'routing_landmarks',
            at: '2026-12-08T03:00:00Z',
          },
          retry_at: '2026-12-12T02:00:00Z',
        }}
      />,
    )
    const status = screen.getByTestId('landmarks-status')
    expect(status).toHaveTextContent(
      /^Routing-Landmarken: Das Berechnen ist 3-mal hintereinander fehlgeschlagen\. Der nächste Versuch folgt frühestens .+; prüfe das Server-Log\.$/,
    )
    expect(status).not.toHaveTextContent('out of memory')
    expect(status).not.toHaveTextContent('nächste Lauf')
  })

  it('says that the next run tries again while no backoff holds it back', () => {
    render(
      <LandmarksStatus
        landmarks={{
          state: 'failed',
          outdated: false,
          error: { code: 'routing_landmarks_failed', params: { failures: 1 } },
        }}
      />,
    )
    expect(screen.getByTestId('landmarks-status')).toHaveTextContent(
      'Routing-Landmarken: Das Berechnen ist fehlgeschlagen. Der nächste Lauf versucht es erneut.',
    )
  })

  it('names a stopped computation and a failure without details', () => {
    const { rerender } = render(
      <LandmarksStatus
        landmarks={{
          state: 'failed',
          outdated: false,
          error: { code: 'routing_landmarks_stopped', params: { failures: 0 } },
        }}
      />,
    )
    expect(screen.getByTestId('landmarks-status')).toHaveTextContent(
      'Routing-Landmarken: Das Berechnen wurde unterbrochen. Der nächste Lauf setzt es fort.',
    )
    rerender(<LandmarksStatus landmarks={{ state: 'failed', outdated: false, error: null }} />)
    expect(screen.getByTestId('landmarks-status')).toHaveTextContent(
      'Routing-Landmarken: Das Berechnen ist fehlgeschlagen. Der nächste Lauf versucht es erneut.',
    )
  })

  it('has its texts in every locale', () => {
    for (const lng of ['de', 'en', 'fr', 'it', 'es']) {
      for (const key of ['label', 'current', 'currentNoTime', 'outdated', 'stopped']) {
        expect(i18n.exists(`geodata.landmarks.${key}`, { lng }), `${lng} ${key}`).toBe(true)
      }
      for (const key of ['failedNext', 'failedRetry']) {
        for (const count of [1, 2]) {
          expect(i18n.exists(`geodata.landmarks.${key}`, { lng, count }), `${lng} ${key} ${count}`).toBe(true)
        }
      }
    }
  })
})
