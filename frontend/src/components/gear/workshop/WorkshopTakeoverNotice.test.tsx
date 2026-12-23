import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it } from 'vitest'
import type { WorkshopTakeoverState } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { WorkshopTakeoverNotice } from './WorkshopTakeoverNotice'

beforeEach(async () => {
  await i18n.changeLanguage('de')
})

describe('WorkshopTakeoverNotice', () => {
  it.each<WorkshopTakeoverState['state']>(['activated', 'checking', 'disabled'])(
    'stays hidden while the state is %s',
    state => {
      const { container } = render(<WorkshopTakeoverNotice takeover={{ state }} />)
      expect(container).toBeEmptyDOMElement()
    },
  )

  it('stays hidden without a state from older servers', () => {
    const { container } = render(<WorkshopTakeoverNotice />)
    expect(container).toBeEmptyDOMElement()
  })

  it('explains why unbalanced legacy data keeps the switch waiting', () => {
    render(<WorkshopTakeoverNotice takeover={{ state: 'unbalanced', reason: 'balance_loss', metric: 'distance_m' }} />)
    const notice = screen.getByRole('status')
    expect(notice).toHaveTextContent('Die Umstellung auf die Werkstatthistorie wartet')
    expect(notice).toHaveTextContent('Gesamtwerte lassen sich nicht vollständig')
    expect(notice).toHaveTextContent('Betroffener Wert: Distanz.')
    expect(notice).toHaveTextContent('automatisch erneut geprüft')
    expect(screen.getAllByRole('status')).toHaveLength(1)
  })

  // An invalid stored total no longer holds the switch back; a check stored before says so in general terms.
  it.each(['future_code', 'invalid_balance'])('falls back to a general reason for the code %s', reason => {
    render(<WorkshopTakeoverNotice takeover={{ state: 'unbalanced', reason }} />)
    expect(screen.getByRole('status')).toHaveTextContent('ergeben keine stimmige Summe')
  })

  it('names blocking entries and the time of the next attempt', () => {
    const { unmount } = render(<WorkshopTakeoverNotice takeover={{ state: 'blocked', codes: ['overlap'] }} />)
    expect(screen.getByRole('status')).toHaveTextContent('nicht in die Historie übernehmen')
    unmount()
    render(<WorkshopTakeoverNotice takeover={{ state: 'retrying', nextAttemptAt: '2030-01-02T10:00:00Z' }} />)
    const notice = screen.getByRole('status')
    expect(notice).toHaveTextContent('Ein neuer Versuch startet automatisch am')
    expect(notice).toHaveTextContent('2030')
    expect(notice).toHaveTextContent('Du musst nichts tun.')
  })

  it('tells a failed switch apart from one that is tried again', () => {
    const { rerender } = render(<WorkshopTakeoverNotice takeover={{ state: 'failed', reason: 'permanent' }} />)
    const notice = screen.getByRole('status')
    expect(notice).toHaveTextContent('Die Umstellung auf die Werkstatthistorie ist fehlgeschlagen')
    expect(notice).toHaveTextContent('den ein neuer Versuch nicht behebt')
    expect(notice).toHaveTextContent('Die Administration ist informiert.')
    rerender(<WorkshopTakeoverNotice takeover={{ state: 'failed', reason: 'exhausted' }} />)
    expect(notice).toHaveTextContent('Mehrere Versuche sind an einer Störung des Servers gescheitert.')
  })

  it('names the retry time in the workshop zone', () => {
    const at = '2030-01-02T23:30:00Z'
    const { unmount } = render(
      <WorkshopTakeoverNotice takeover={{ state: 'retrying', nextAttemptAt: at, zone: 'Pacific/Auckland' }} />,
    )
    // 23:30 UTC is 12:30 on the next day in that zone, whatever the browser zone is.
    expect(screen.getByRole('status')).toHaveTextContent('03.01.2030, 12:30')
    unmount()
    render(<WorkshopTakeoverNotice takeover={{ state: 'retrying', nextAttemptAt: at, zone: 'Not/AZone' }} />)
    expect(screen.getByRole('status')).toHaveTextContent('Ein neuer Versuch startet automatisch am')
  })

  it('names the part behind a total that does not add up and links to its equipment', () => {
    render(
      <MemoryRouter>
        <WorkshopTakeoverNotice
          takeover={{
            state: 'unbalanced',
            reason: 'balance_loss',
            metric: 'distance_m',
            items: [
              {
                target: { kind: 'part', id: 'p1' },
                code: 'balance_loss',
                metric: 'distance_m',
                name: 'Kette Test',
                gearId: 'g1',
                gearName: 'Testrad',
              },
            ],
          }}
        />
      </MemoryRouter>,
    )
    const list = screen.getByRole('list', { name: 'Betroffene Einträge' })
    expect(list).toHaveTextContent('Kette Test · an Testrad')
    expect(list).toHaveTextContent('Gesamtwert für Distanz lässt sich nicht aus deinen Aktivitäten herleiten')
    expect(within(list).getByRole('link', { name: 'Testrad öffnen' })).toHaveAttribute('href', '/gear/g1')
    // The cause is said once, with the entry, and the closing note stays short.
    const notice = screen.getByRole('status')
    expect(notice.textContent?.match(/herleiten/g)).toHaveLength(1)
    expect(notice).not.toHaveTextContent('Betroffener Wert')
    expect(notice).not.toHaveTextContent('Administration')
    expect(notice).toHaveTextContent('Nach deiner Änderung wird automatisch erneut geprüft.')
  })

  it('lists blocking entries with a general cause and no link for deleted ones', () => {
    render(
      <MemoryRouter>
        <WorkshopTakeoverNotice
          takeover={{
            state: 'blocked',
            codes: ['futureCode', 'unresolved_assignment'],
            items: [
              { target: { kind: 'part', id: 'p2' }, code: 'futureCode', name: 'Reifen' },
              { target: { kind: 'gear', id: 'g9' }, code: 'unresolved_assignment' },
            ],
          }}
        />
      </MemoryRouter>,
    )
    const list = screen.getByRole('list', { name: 'Betroffene Einträge' })
    expect(list).toHaveTextContent('Reifen: Dieser Eintrag lässt sich so nicht in die Historie übernehmen.')
    expect(within(list).getByRole('link', { name: 'Zur Ausrüstung' })).toHaveAttribute('href', '/gear')
    expect(list).toHaveTextContent('Ausrüstung ohne Namen: Aktivitäten sind dieser Ausrüstung zugeordnet')
    expect(within(list).getAllByRole('link')).toHaveLength(1)
  })
})
