import '@testing-library/jest-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ChatToolConfirm, { type ToolConfirmRequest } from './ChatToolConfirm'
import { confirmChatToolCall } from '@/api/chat'
import { i18n } from '@/i18n/i18n'
import { fmtDateTime } from '@/lib/format'
import ChatToolAutoConfirmed from './ChatToolAutoConfirmed'

vi.mock('@/api/chat', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/chat')>()),
  confirmChatToolCall: vi.fn().mockResolvedValue(undefined),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

const HASH = 'c'.repeat(64)

function request(overrides: Partial<ToolConfirmRequest> = {}): ToolConfirmRequest {
  return {
    toolCallID: 'call-1',
    confirmationID: '11111111-2222-4333-8444-555555555555',
    tool: 'create_gear',
    summary: 'Neues Gear anlegen',
    expiresAtISO: new Date(Date.now() + 60_000).toISOString(),
    sessionID: 'session-1',
    status: 'pending',
    ...overrides,
  }
}

describe('ChatToolConfirm', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('posts confirmation on click', async () => {
    const onConfirmed = vi.fn()
    render(<ChatToolConfirm request={request()} onConfirmed={onConfirmed} onDeclined={vi.fn()} />)

    fireEvent.click(screen.getByRole('button', { name: /bestätigen/i }))

    await waitFor(() => {
      expect(confirmChatToolCall).toHaveBeenCalledWith('session-1', {
        tool_call_id: 'call-1',
        confirmation_id: '11111111-2222-4333-8444-555555555555',
        confirmed: true,
      })
      expect(onConfirmed).toHaveBeenCalled()
    })
  })

  it('does not post when expired', () => {
    render(
      <ChatToolConfirm
        request={request({ expiresAtISO: new Date(Date.now() - 1000).toISOString() })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: /bestätigen/i }))

    expect(confirmChatToolCall).not.toHaveBeenCalled()
  })

  it('renders structured preview details', () => {
    render(
      <ChatToolConfirm
        request={request({ preview: { tool: 'create_gear', arguments: { name: 'Kette' } } })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )

    expect(screen.getByText(/\"name\": \"Kette\"/)).toBeInTheDocument()
  })

  it('renders update_gear_metadata preview field names and attribute keys on one localized line without values', () => {
    const { container } = render(
      <ChatToolConfirm
        request={request({
          tool: 'update_gear_metadata',
          summary: 'Update gear Dive Tank: notes, volume, serial_number',
          preview: {
            kind: 'update_gear_metadata',
            gear_id: '11111111-1111-1111-1111-111111111111',
            gear_name: 'Dive Tank',
            fields: ['notes', 'volume'],
            attribute_keys: ['volume', 'serial_number'],
            attribute_changes: { serial_number: 'SN-HIDDEN-123' },
          },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )

    expect(container).toHaveTextContent(/Gear:\s*Dive Tank/)
    expect(container).toHaveTextContent(/Felder:\s*notes, volume, serial_number/)
    expect(container).not.toHaveTextContent('SN-HIDDEN-123')
  })

  it.each([
    { lat: 12.345678, lng: 23.456789, links: 2, location: '12.345678, 23.456789', weather: true },
    { lat: 12.345678, lng: 23.456789, links: 0, location: '12.345678, 23.456789', weather: false },
    { lat: null, lng: null, links: 2, location: 'Ort entfernen', weather: false },
  ])('shows proposed tag location $location with $links direct links', ({ lat, lng, links, location, weather }) => {
    const { container } = render(
      <ChatToolConfirm
        request={request({
          tool: 'update_tag',
          summaryParams: { tag: 'Studio', fields: 'name, description, location' },
          autoConfirmReason: 'sensitive_action',
          preview: {
            tool: 'update_tag',
            arguments: {
              prepared_assignments: links,
              fields: {
                lat,
                lng,
                name: 'Training',
                description: 'Halle',
                color: '#334455',
                conditions: [{ value: 42 }],
              },
            },
          },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )
    expect(container).toHaveTextContent(`Direkt verknüpfte Aufnahmen: ${links}`)
    expect(container).toHaveTextContent(location)
    expect(container).toHaveTextContent(/Training.*Halle.*#334455.*42/)
    expect(container).toHaveTextContent('Bestätige die Änderung von Hand.')
    expect(container).not.toHaveTextContent(/prepared_assignments|Diese Regel|\[object Object\]/)
    if (weather) expect(container).toHaveTextContent(/Wetterdienst.*vier Nachkommastellen.*UTC/)
    else expect(container).not.toHaveTextContent(/Wetterdienst/)
  })

  it('shows planned tag changes and the weather notice on manual and automatic cards', () => {
    const assignment = request({
      tool: 'bulk_tag_activities',
      summaryParams: { tag: 'Studio', action: 'add', count: 2, affected: 1, unchanged: 1 },
      preview: { tag_name: 'Studio', mode: 'add', count: 2, activity_count: 1, unchanged: 1 },
    })
    const { container, rerender } = render(
      <ChatToolConfirm request={assignment} onConfirmed={vi.fn()} onDeclined={vi.fn()} />,
    )
    expect(container).toHaveTextContent('Betroffene Aktivitäten: 1')
    expect(container).toHaveTextContent(/2 ausgewählt.*Wetterdienst.*vier Nachkommastellen.*UTC/)
    rerender(<ChatToolAutoConfirmed request={{ ...assignment, source: 'auto_all', status: 'confirmed' }} />)
    expect(container).toHaveTextContent(/2 ausgewählt.*Wetterdienst.*vier Nachkommastellen.*UTC/)
  })

  it('shows the base, the sports and every change of a routing profile variant', async () => {
    const preview = {
      kind: 'routing_profile_variant',
      name: 'Waldrunde',
      base: { key: 'synthetic', name: 'Sample', base_profile: 'gravel', own: true },
      predicates: [{ sport: 'cycling', sub_type: 'gravel_cycling' }],
      modifier_filters: { is_electric: true },
      changes: [
        { field: 'forest_bonus', old: 0.3, new: 0.85 },
        { field: 'primary_cost', old: 3, new: null },
        { field: 'max_mtb_scale', old: 2, new: 0 },
        { field: 'max_sac_scale', old: 0, new: -1 },
        { field: 'surface_tendency', old: 'mixed', new: 'paved' },
        { field: 'max_trail_visibility', old: 3, new: 0 },
        { field: 'max_via_ferrata', old: 4, new: 0 },
        { field: 'allow_steps', old: false, new: true },
        { field: 'allow_unscaled_via_ferrata', old: false, new: true },
        { field: 'snap_threshold_m', old: 50, new: 80 },
      ],
    }
    const { container, rerender } = render(
      <ChatToolConfirm request={request({ preview })} onConfirmed={vi.fn()} onDeclined={vi.fn()} />,
    )
    const text = container.querySelector('pre')?.textContent ?? ''
    for (const line of [
      'Name: Waldrunde',
      'Basis: Sample (Gravel, eigenes Profil)',
      'E-Antrieb: ja',
      'Primärstraße: 3 → gesperrt',
      'S2 → S0',
      'T0 → keine Grenze',
      'Untergrund: Gemischt → Asphalt',
      '3 → keine Grenze',
      '4 → 0',
      'nein → ja',
      '50 → 80',
      'Die Variante wird nicht zum Standardprofil.',
    ]) {
      expect(text).toContain(line)
    }
    expect(text).toMatch(/0,3 → 0,85/)
    expect(text).not.toMatch(/_cost|_scale|allow_|snap_|routePlanner|chatPage/)

    const shared = { ...preview, base: { ...preview.base, own: false }, modifier_filters: {} }
    rerender(<ChatToolConfirm request={request({ preview: shared })} onConfirmed={vi.fn()} onDeclined={vi.fn()} />)
    expect(container.querySelector('pre')).toHaveTextContent('gemeinsames Profil')
    expect(container.querySelector('pre')).not.toHaveTextContent('E-Antrieb')
  })

  it('shows the agreed selection when confirming by hand and automatically', () => {
    const sample = '44444444-4444-4444-8444-000000000001'
    const recompute = request({
      tool: 'start_recompute_activities',
      summaryParams: { count: 12 },
      preview: {
        criteria: { sport_type: 'cycling', date_from: '2026-03-01', date_to: '2026-03-31', country_codes: ['CH'] },
        sample_ids: [sample],
        activity_count: 12,
        scope: ['lift_stats'],
        gear_usage_may_change: true,
      },
    })
    const { container, rerender } = render(
      <ChatToolConfirm request={recompute} onConfirmed={vi.fn()} onDeclined={vi.fn()} />,
    )
    const shown =
      /Aktivitäten: 12.*Lift-Werte.*Gear-Nutzung ändern.*Radfahren.*Von: 1. März 2026.*Bis: 31. März 2026.*Schweiz.*0001/s
    expect(container).toHaveTextContent(shown)
    rerender(<ChatToolAutoConfirmed request={{ ...recompute, source: 'auto_all', status: 'confirmed' }} />)
    fireEvent.click(screen.getByRole('button', { expanded: false }))
    expect(container).toHaveTextContent(shown)
  })

  it('renders compact activity sample fields from backend previews', () => {
    render(
      <ChatToolConfirm
        request={request({
          preview: {
            sample_activities: [
              { title: 'Kurze Runde', date: '2026-05-13', sport: 'cycling', km: 9.4 },
              { title: 'Ältere Runde', date: '12.04.2025', sport: 'cycling', km: 8.1 },
            ],
          },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )

    expect(screen.getByText(/Kurze Runde · 13\.05\.2026 · cycling · 9,4 km/)).toBeInTheDocument()
    expect(screen.getByText(/Ältere Runde · 12\.04\.2025 · cycling · 8,1 km/)).toBeInTheDocument()
  })

  it('does not render raw args when the backend does not provide a confirmation preview', () => {
    render(
      <ChatToolConfirm request={request({ args: { name: 'Kette' } })} onConfirmed={vi.fn()} onDeclined={vi.fn()} />,
    )

    expect(screen.queryByText(/\"name\": \"Kette\"/)).not.toBeInTheDocument()
  })

  it('does not confirm from a global Enter keypress or autofocus the confirm action', () => {
    render(
      <>
        <button type="button">Vorheriger Fokus</button>
        <ChatToolConfirm request={request()} onConfirmed={vi.fn()} onDeclined={vi.fn()} />
      </>,
    )

    expect(screen.getByRole('button', { name: /bestätigen/i })).not.toHaveFocus()
    const previous = screen.getByRole('button', { name: 'Vorheriger Fokus' })
    previous.focus()

    fireEvent.keyDown(window, { key: 'Enter' })

    expect(confirmChatToolCall).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: /bestätigen/i })).not.toHaveFocus()
  })

  it('shows an inline error and prevents another answer when confirmation fails', async () => {
    vi.mocked(confirmChatToolCall).mockRejectedValueOnce(new Error('Backend nicht erreichbar'))
    const onConfirmed = vi.fn()
    render(<ChatToolConfirm request={request()} onConfirmed={onConfirmed} onDeclined={vi.fn()} />)

    fireEvent.click(screen.getByRole('button', { name: /bestätigen/i }))

    expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('chatPage.confirm.sendFailed'))
    expect(screen.queryByText(/Bestätigt/i)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /bestätigen/i })).toBeDisabled()
    expect(onConfirmed).not.toHaveBeenCalled()
  })

  it('formats localized external_read previews for live weather and external geocoding', () => {
    const { rerender } = render(
      <ChatToolConfirm
        request={request({
          tool: 'query_weather_at_point_time',
          preview: {
            kind: 'external_read',
            purpose: 'live_weather',
            provider: 'Open-Meteo',
            lat: 47.1234,
            lng: 11.5678,
            time: '2026-12-07T12:00:00Z',
          },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )

    expect(screen.getByText(/Zweck: Live-Wetterabfrage/)).toBeInTheDocument()
    expect(screen.getByText(/Anbieter: Open-Meteo/)).toBeInTheDocument()
    expect(screen.getByText(/Koordinaten: 47\.1234, 11\.5678/)).toBeInTheDocument()

    // Each lookup says whether it is about now or the past, and in UTC when.
    for (const [kind, summary, purpose] of [
      ['current_place', 'Aktuelles Wetter über externen Dienst abrufen?', /Zweck: Aktuelles Wetter abfragen/],
      ['dated_place', 'Vergangenes Wetter über externen Dienst abrufen?', /Zweck: Vergangenes Wetter abfragen/],
      ['activity_point_time', 'Vergangenes Wetter über externen Dienst abrufen?', /Zweck: Vergangenes Wetter abfragen/],
    ] as const) {
      rerender(
        <ChatToolConfirm
          request={request({
            toolCallID: `call-${kind}`,
            tool: 'query_weather_at_point_time',
            preview: {
              kind: 'external_read',
              purpose: 'live_weather',
              provider: 'Open-Meteo',
              model: 'dwd_icon_d2',
              lat: 47.1235,
              lng: 11.2,
              elevation_m: 1650,
              time: '2031-02-01T23:30:00Z',
              query_kind: kind,
            },
          })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
        />,
      )
      expect(screen.getByText(summary)).toBeInTheDocument()
      const preview = screen.getByText(purpose)
      expect(preview).toHaveTextContent('Anbieter: Open-Meteo (dwd_icon_d2)')
      expect(preview).toHaveTextContent('Koordinaten: 47.1235, 11.2000')
      expect(preview).toHaveTextContent('Höhe: 1.650 m')
      expect(preview).toHaveTextContent('Zeitpunkt: 1.2.2031, 23:30:00 UTC')
    }

    rerender(
      <ChatToolConfirm
        request={request({
          toolCallID: 'call-geo',
          tool: 'geocode_place',
          preview: {
            kind: 'external_read',
            purpose: 'external_geocoding',
            query: 'Alpine Pass',
          },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )

    expect(screen.getByText(/Zweck: Externe Ortssuche/)).toBeInTheDocument()
    expect(screen.getByText(/Suche: Alpine Pass/)).toBeInTheDocument()
  })

  it('renders read-only historical confirmations without alertdialog, buttons, or countdown', () => {
    render(
      <ChatToolConfirm
        request={request({
          status: 'confirmed',
          readOnly: true,
          expiresAtISO: new Date(Date.now() - 60_000).toISOString(),
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )

    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /bestätigen/i })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /abbrechen/i })).not.toBeInTheDocument()
    expect(screen.getByText('Bestätigt')).toBeInTheDocument()
    expect(screen.queryByText(/Bestätigung abgelaufen/)).not.toBeInTheDocument()
  })

  describe('session grant', () => {
    const checkboxName = 'Einzelne Änderungen in dieser Sitzung ohne Nachfrage ausführen'

    it('offers the checkbox only when the backend offers it and a handler exists', () => {
      const { rerender } = render(
        <ChatToolConfirm request={request()} onConfirmed={vi.fn()} onDeclined={vi.fn()} onSetSessionGrant={vi.fn()} />,
      )
      expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()

      rerender(
        <ChatToolConfirm
          request={request({ sessionAutoConfirmOffer: true, modelIdentityHash: HASH })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
        />,
      )
      expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()

      rerender(
        <ChatToolConfirm
          request={request({ sessionAutoConfirmOffer: true, modelIdentityHash: HASH })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
          onSetSessionGrant={vi.fn()}
        />,
      )
      expect(screen.getByRole('checkbox', { name: new RegExp(checkboxName) })).not.toBeChecked()
    })

    it('offers no checkbox when the request names no model', () => {
      render(
        <ChatToolConfirm
          request={request({ sessionAutoConfirmOffer: true })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
          onSetSessionGrant={vi.fn()}
        />,
      )
      expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()
    })

    it('grants and clears the session setting without confirming the pending write', async () => {
      const onSetSessionGrant = vi.fn().mockResolvedValue(undefined)
      render(
        <ChatToolConfirm
          request={request({ sessionAutoConfirmOffer: true, modelIdentityHash: HASH })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
          onSetSessionGrant={onSetSessionGrant}
        />,
      )

      const checkbox = screen.getByRole('checkbox', { name: new RegExp(checkboxName) })
      fireEvent.click(checkbox)

      await waitFor(() => expect(checkbox).toBeChecked())
      expect(onSetSessionGrant).toHaveBeenLastCalledWith({ enabled: true, identityHash: HASH })
      expect(confirmChatToolCall).not.toHaveBeenCalled()

      fireEvent.click(checkbox)
      await waitFor(() => expect(checkbox).not.toBeChecked())
      expect(onSetSessionGrant).toHaveBeenLastCalledWith({ enabled: false })
    })

    it('keeps the box unchecked and explains an instance limit', async () => {
      const onSetSessionGrant = vi
        .fn()
        .mockRejectedValue(Object.assign(new Error('limit'), { json: { error: 'chat_write_trust.instance_limit' } }))
      render(
        <ChatToolConfirm
          request={request({ sessionAutoConfirmOffer: true, modelIdentityHash: HASH })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
          onSetSessionGrant={onSetSessionGrant}
        />,
      )

      fireEvent.click(screen.getByRole('checkbox', { name: new RegExp(checkboxName) }))

      expect(await screen.findByRole('alert')).toHaveTextContent(
        'Diese Instanz erlaubt keine automatischen Änderungen.',
      )
      expect(screen.getByRole('checkbox', { name: new RegExp(checkboxName) })).not.toBeChecked()
    })

    it('reports a model change and keeps the box unchecked', async () => {
      const onSetSessionGrant = vi
        .fn()
        .mockRejectedValue(Object.assign(new Error('changed'), { json: { error: 'chat_write_trust.model_changed' } }))
      render(
        <ChatToolConfirm
          request={request({ sessionAutoConfirmOffer: true, modelIdentityHash: HASH })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
          onSetSessionGrant={onSetSessionGrant}
        />,
      )

      fireEvent.click(screen.getByRole('checkbox', { name: new RegExp(checkboxName) }))

      expect(await screen.findByRole('alert')).toHaveTextContent('Das Chat-Modell hat sich geändert.')
      expect(screen.getByRole('checkbox', { name: new RegExp(checkboxName) })).not.toBeChecked()
    })

    it('shows the generic failure for other errors, including a missing model', async () => {
      const onSetSessionGrant = vi
        .fn()
        .mockRejectedValue(Object.assign(new Error('none'), { json: { error: 'chat_write_trust.model_unavailable' } }))
      render(
        <ChatToolConfirm
          request={request({ sessionAutoConfirmOffer: true, modelIdentityHash: HASH })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
          onSetSessionGrant={onSetSessionGrant}
        />,
      )

      fireEvent.click(screen.getByRole('checkbox', { name: new RegExp(checkboxName) }))

      expect(await screen.findByRole('alert')).toHaveTextContent('Die Einstellung konnte nicht gespeichert werden.')
      expect(screen.getByRole('checkbox', { name: new RegExp(checkboxName) })).not.toBeChecked()
    })

    it('does not offer the checkbox on historical confirmations', () => {
      render(
        <ChatToolConfirm
          request={request({ sessionAutoConfirmOffer: true, readOnly: true, status: 'confirmed' })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
        />,
      )
      expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()
    })
  })

  describe('auto confirm reason', () => {
    it('explains why third-party text and the choice step ask', () => {
      const { rerender } = render(
        <ChatToolConfirm
          request={request({ autoConfirmReason: 'foreign_content' })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
        />,
      )
      expect(screen.getByText(/Texte von Dritten gelesen/)).toBeInTheDocument()

      rerender(
        <ChatToolConfirm
          request={request({ autoConfirmReason: 'choice_step' })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
        />,
      )
      expect(screen.getByText(/schon im ersten Schritt vorgeschlagen/)).toBeInTheDocument()
    })

    it.each([
      ['model_not_trusted', /Automatische Bestätigung ist für dieses Modell nicht eingeschaltet/],
      ['instance_limit', /diese Instanz keine automatischen Änderungen erlaubt/],
      ['not_single_object', /nur Änderungen an genau einem Eintrag ohne Nachfrage laufen/],
      ['object_limit', /mehr als 25 Einträge betrifft oder ihr Umfang vorab nicht feststeht/],
      ['message_limit', /schon 5 Änderungen automatisch ausgeführt/],
      ['unavailable', /gerade nicht gelesen werden konnte/],
    ])('explains the reason %s', (reason, text) => {
      render(
        <ChatToolConfirm request={request({ autoConfirmReason: reason })} onConfirmed={vi.fn()} onDeclined={vi.fn()} />,
      )
      expect(screen.getByText(text)).toBeInTheDocument()
    })

    it('shows model_not_trusted more quietly than the reasons that interrupt a level', () => {
      const { rerender } = render(
        <ChatToolConfirm
          request={request({ autoConfirmReason: 'model_not_trusted' })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
        />,
      )
      expect(screen.getByText(/nicht eingeschaltet/)).toHaveClass('text-[11px]')

      rerender(
        <ChatToolConfirm
          request={request({ autoConfirmReason: 'object_limit' })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
        />,
      )
      expect(screen.getByText(/mehr als 25 Einträge/)).toHaveClass('text-xs')
    })

    it('adds no text for an unknown reason or on historical confirmations', () => {
      const { rerender } = render(
        <ChatToolConfirm
          request={request({ autoConfirmReason: 'something_new' })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
        />,
      )
      expect(screen.queryByText(/Du wirst gefragt/)).not.toBeInTheDocument()

      rerender(
        <ChatToolConfirm
          request={request({ autoConfirmReason: 'object_limit', readOnly: true, status: 'confirmed' })}
          onConfirmed={vi.fn()}
          onDeclined={vi.fn()}
        />,
      )
      expect(screen.queryByText(/mehr als 25 Einträge/)).not.toBeInTheDocument()
    })
  })
})

describe('automation rule confirmation', () => {
  const rule = {
    name: 'Evening run',
    trigger_event: 'on_import',
    is_active: true,
    priority: 17,
    stop_on_match: false,
    apply_retroactively: true,
    conditions_logic: 'or',
    conditions: [
      { field: 'has_gps', op: 'eq', value: true },
      { field: 'has_tag', op: 'eq', value: 'tag-id' },
    ],
    actions: [{ action: 'add_tag', params: { tag_id: 'tag-id' } }],
  }
  const preview = {
    kind: 'automation_rule',
    rule,
    target_names: { 'tag-id': 'Weekend', 'schedule-id': 'Weekly summary' },
    sensitive_actions: [],
  }
  it('shows the counting scope and direction before confirming a sensitive rule change', () => {
    const before = [{ action: 'set_field', params: { field: 'exclude_from_heatmap', value: true } }]
    const after = [{ action: 'set_counting', params: { areas: ['gear'], counts: true } }]
    const { container } = render(
      <ChatToolConfirm
        request={request({
          tool: 'update_automation_rule',
          autoConfirmReason: 'sensitive_action',
          preview: {
            ...preview,
            rule: { ...rule, actions: after },
            sensitive_actions: [{ action: 'set_counting' }],
            changes: [{ field: 'actions', before, after }],
          },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )
    expect(screen.getByRole('note')).toHaveTextContent(i18n.t('automationRules.summary.actions.set_counting'))
    expect(container).toHaveTextContent(
      `${i18n.t('counting.rule.excluded')} · ${i18n.t('counting.areas.heatmap.label')}`,
    )
    expect(container).toHaveTextContent(`${i18n.t('counting.rule.counts')} · ${i18n.t('counting.areas.gear.label')}`)
  })

  it('says when a rule also changes older activities, also against the setting of an included rule', () => {
    const show = (more: object) => (
      <ChatToolConfirm
        request={request({
          tool: 'enable_automation_rule',
          preview: { ...preview, rule: { ...rule, priority: 0, apply_retroactively: false }, ...more },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />
    )
    const older = i18n.t('chatPage.confirm.preview.rule.reachesOlder')
    const setting = () => screen.getByText(i18n.t('chatPage.confirm.preview.rule.retroactive')).nextElementSibling
    const { rerender } = render(show({}))
    expect(screen.queryByText(older)).not.toBeInTheDocument()
    expect(setting()).toHaveTextContent(i18n.t('common.no'))
    rerender(show({ reaches_older_activities: true }))
    expect(screen.getByText(older)).toBeInTheDocument()
    expect(setting()).toHaveTextContent(i18n.t('common.yes'))
    expect(screen.getByText(i18n.t('ruleEditor.priority')).nextElementSibling).toHaveTextContent('0')
  })

  it('shows a nested rule and masked changes without offering a session grant', () => {
    const url = 'https://owner:never-show@receiver.example/path?key=private-value#private-anchor'
    const webhook = { action: 'webhook', params: { url } }
    const branches = [
      {
        type: 'if',
        condition_groups: [{ logic: 'or', conditions: rule.conditions }],
        actions: [{ action: 'run_task', params: { schedule_id: 'schedule-id' } }],
      },
      { type: 'else', actions: [webhook] },
    ]
    const { container } = render(
      <ChatToolConfirm
        request={request({
          tool: 'update_automation_rule',
          autoConfirmReason: 'sensitive_action',
          modelIdentityHash: HASH,
          sessionAutoConfirmOffer: true,
          preview: {
            ...preview,
            rule: { ...rule, branches },
            sensitive_actions: [{ action: 'run_task' }, { action: 'webhook', url, redacted: true }],
            changes: [
              { field: 'actions', before: [webhook], after: rule.actions },
              { field: 'name', before: 'Old name', after: rule.name },
            ],
          },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
        onSetSessionGrant={vi.fn()}
      />,
    )
    expect(screen.getByRole('note')).toHaveTextContent('Sensible Aktionen')
    expect(screen.getByRole('note')).toHaveTextContent('https://receiver.example/path')
    expect(screen.getByRole('note')).toHaveTextContent('ausgeblendet')
    expect(container).toHaveTextContent('Bestätige die Änderung von Hand')
    expect(container).toHaveTextContent('Beim Import')
    expect(container).toHaveTextContent(/WENN.*GPS.*ODER.*Weekend.*DANN.*Weekly summary.*SONST/)
    expect(container).toHaveTextContent(/Vorher.*Old name.*Nachher.*Evening run/)
    expect(container).not.toHaveTextContent(
      /never-show|private-value|private-anchor|tag-id|schedule-id|automation_rule"/,
    )
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()
  })
  function renderGeofenceChange(before: unknown, after: unknown) {
    const conditions = (value: unknown) => [{ field: 'geofence', op: 'eq', value }]
    return render(
      <ChatToolConfirm
        request={request({
          tool: 'update_automation_rule',
          preview: {
            ...preview,
            rule: { ...rule, conditions: conditions(after) },
            changes: [{ field: 'conditions', before: conditions(before), after: conditions(after) }],
          },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    ).container
  }
  it('shows a radius-only change with legacy circle defaults and precise coordinates', () => {
    const center = { lat: '1.00000001', lon: -2 }
    const card = renderGeofenceChange({ ...center, radius_m: '50' }, { ...center, radius_m: 51 })
    expect(card).toHaveTextContent(/WENN.*Startpunkt.*innerhalb.*Kreis.*Breite: 1,00000001.*Länge: −2.*Radius: 51 m/)
    expect(card).toHaveTextContent(/Vorher.*Radius: 50 m.*Nachher.*Radius: 51 m/)
  })
  it('distinguishes a moved hole in an otherwise identical polygon', () => {
    const zone = (x: number) => ({
      check: 'track',
      mode: 'outside',
      shape: 'polygon',
      polygon: JSON.stringify({
        type: 'Polygon',
        coordinates: [
          [
            [0, 0],
            [5, 0],
            [5, 5],
            [0, 5],
            [0, 0],
          ],
          [
            [1, 1],
            [1, 2],
            [x, 1],
            [1, 1],
          ],
        ],
      }),
    })
    const card = renderGeofenceChange(zone(2), zone(2.00000001))
    expect(card).toHaveTextContent(/Track.*außerhalb.*Polygon.*5.*5.*Ausschnitt 1/)
    expect(card).toHaveTextContent(/Vorher.*\(1; 2\).*Nachher.*\(1; 2,00000001\)/)
  })
  it('shows a zero minimum stay only for dwell checks', () => {
    const circle = { lat: 1, lon: 2, radius_m: 10, min_dwell_s: 0 }
    const card = renderGeofenceChange({ ...circle, check: 'end' }, { ...circle, check: 'dwell' })
    expect(card).toHaveTextContent(/Vorher.*Endpunkt.*Nachher.*Aufenthalt.*Mindestaufenthalt \(s\) 0/)
    expect(card.textContent?.match(/Mindestaufenthalt/g)).toHaveLength(2)
  })
  it('keeps zero matching activities and filters visible', () => {
    const { container } = render(
      <ChatToolConfirm
        request={request({
          tool: 'apply_automation_rule_retroactively',
          preview: {
            ...preview,
            activity_count: 0,
            filter: { from: '2026-01-01', to: '2026-01-31', sport_type: 'running' },
          },
        })}
        onConfirmed={vi.fn()}
        onDeclined={vi.fn()}
      />,
    )
    expect(container).toHaveTextContent(/Aktivitäten in der Auswahl\s*0/)
    expect(container).toHaveTextContent(/Von 2026-01-01.*Bis 2026-01-31.*Laufen/)
    expect(screen.queryByRole('note')).not.toBeInTheDocument()
  })
  it('keeps the rule readable after an automatic confirmation', () => {
    const { container } = render(
      <ChatToolAutoConfirmed request={request({ tool: 'create_automation_rule', source: 'auto_all', preview })} />,
    )
    expect(container).not.toHaveTextContent('Weekend')
    fireEvent.click(screen.getByRole('button', { name: 'Vorschau anzeigen' }))
    expect(container).toHaveTextContent(/Evening run.*WENN.*ODER.*Weekend/)
  })
})

describe('health confirmations', () => {
  it.each(['manual', 'automatic'])('shows the supplied sleep stages in minutes for %s confirmation', mode => {
    const sleep = request({
      tool: 'record_health_metric',
      summaryParams: { metric: 'sleep_hours', value: '420 min', date: '2026-03-04' },
      preview: { arguments: { deep_minutes: 0, rem_minutes: 47 } },
    })
    const { container } = render(
      mode === 'automatic' ? (
        <ChatToolAutoConfirmed request={sleep} />
      ) : (
        <ChatToolConfirm request={sleep} onConfirmed={vi.fn()} onDeclined={vi.fn()} />
      ),
    )
    expect(container).toHaveTextContent(/Schlafdauer.*420 min.*2026-03-04.*Tiefschlaf 0 min.*REM-Schlaf 47 min/)
    expect(container).not.toHaveTextContent('Stunden')
  })

  it('shows when a new night began and ended', () => {
    const night = request({
      tool: 'record_health_metric',
      summaryParams: { metric: 'sleep_hours', value: '420 min', date: '2026-03-04' },
      preview: {
        arguments: {
          total_minutes: 420,
          sleep_start_iso: '2026-03-03T23:30:00+01:00',
          sleep_end_iso: '2026-03-04T07:15:00+01:00',
        },
      },
    })
    const { container } = render(<ChatToolConfirm request={night} onConfirmed={vi.fn()} onDeclined={vi.fn()} />)
    expect(container).toHaveTextContent(
      `Schlaf von ${fmtDateTime('2026-03-03T22:30:00Z')} bis ${fmtDateTime('2026-03-04T06:15:00Z')}`,
    )
  })

  it.each([
    ['de', '70,501 kg', '18,1254', '59,4217 ms'],
    ['en', '70.501 kg', '18.1254', '59.4217 ms'],
  ])('formats confirmed measurements in %s', async (lang, kg, fat, ms) => {
    const previous = i18n.language
    await i18n.changeLanguage(lang)
    try {
      const reading = (metric: string, args: Record<string, number>) =>
        request({
          tool: 'record_health_metric',
          summaryParams: { metric, value: 'fallback', date: '2026-03-04' },
          preview: { arguments: args },
        })
      const { container, unmount } = render(
        <>
          <ChatToolAutoConfirmed request={reading('weight_kg', { kg: 70.501, body_fat_pct: 18.1254 })} />
          <ChatToolAutoConfirmed request={reading('hrv_rmssd', { value_ms: 59.4217 })} />
        </>,
      )
      expect(container).toHaveTextContent(kg)
      expect(container).toHaveTextContent(fat)
      expect(container).toHaveTextContent(ms)
      unmount()
    } finally {
      await i18n.changeLanguage(previous)
    }
  })

  it('explains priority and displays zero body fat for a manual override', () => {
    const weight = request({
      tool: 'record_health_metric',
      autoConfirmReason: 'sensitive_action',
      summaryParams: { metric: 'weight_kg_override', value: '70.501 kg', date: '2026-03-04' },
      preview: { arguments: { kg: 70.501, body_fat_pct: 0, override: true } },
    })
    const { container } = render(<ChatToolConfirm request={weight} onConfirmed={vi.fn()} onDeclined={vi.fn()} />)
    expect(container).toHaveTextContent(/70,501 kg.*Körperfett 0 %.*Vorrang.*ersetzen/)
    expect(container).toHaveTextContent('Bestätige die Änderung von Hand.')
    expect(container).not.toHaveTextContent('Regel')
  })
})
