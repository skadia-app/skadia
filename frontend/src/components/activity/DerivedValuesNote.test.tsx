import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { beforeAll, describe, expect, it } from 'vitest'

import type { ValueCheck, ValueMetricState, ValueSource } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { DerivedValuesNote } from './DerivedValuesNote'

function metric(source: ValueSource): ValueMetricState {
  return {
    effective_source: source,
    effective_value: 1,
    file_value: 1,
    file_origin: null,
    candidates: [],
    suggested: null,
    verdict: null,
    reason_code: null,
    decision: null,
    fallback: false,
    review_state: null,
    acknowledged_at: null,
    version: 1,
    transition: null,
    split_pending: false,
  }
}

function check(derived: string[], d: ValueSource, e: ValueSource, m: ValueSource): ValueCheck {
  return {
    stale: false,
    derived_fields: derived,
    recompute_pending: false,
    algorithm_version: 1,
    distance: metric(d),
    elevation: metric(e),
    moving_time: metric(m),
  }
}

function renderNote(variant: 'charts' | 'laps', vc: ValueCheck | null | undefined) {
  return render(
    <I18nextProvider i18n={i18n}>
      <DerivedValuesNote variant={variant} valueCheck={vc} />
    </I18nextProvider>,
  )
}

describe('DerivedValuesNote', () => {
  beforeAll(async () => {
    await i18n.changeLanguage('de')
  })

  it('joins the derived field names for charts', () => {
    renderNote('charts', check(['distance_m', 'speed_ms', 'grade_pct'], 'gps', 'file', 'file'))
    expect(
      screen.getByText('Diagramme: Distanz, Geschwindigkeit und Steigung folgen der gewählten Quelle.'),
    ).toBeInTheDocument()
  })

  it('renders nothing for charts without derived fields', () => {
    const { container } = renderNote('charts', check([], 'gps', 'file', 'file'))
    expect(container).toBeEmptyDOMElement()
  })

  it('renders nothing without a value check', () => {
    expect(renderNote('laps', null).container).toBeEmptyDOMElement()
    expect(renderNote('laps', undefined).container).toBeEmptyDOMElement()
  })

  it('names only the metrics not taken from the file for laps', () => {
    renderNote('laps', check([], 'file', 'dem', 'gps'))
    expect(screen.getByText('Runden: Höhenmeter und Bewegungszeit folgen der gewählten Quelle.')).toBeInTheDocument()
  })

  it('uses the singular verb for a single metric', () => {
    renderNote('laps', check([], 'gps', 'file', 'file'))
    expect(screen.getByText('Runden: Distanz folgt der gewählten Quelle.')).toBeInTheDocument()
  })

  it('uses the singular verb for a single chart field in English', async () => {
    await i18n.changeLanguage('en')
    try {
      renderNote('charts', check(['distance_m'], 'gps', 'file', 'file'))
      expect(screen.getByText('Charts: Distance follows the chosen source.')).toBeInTheDocument()
    } finally {
      await i18n.changeLanguage('de')
    }
  })

  it('renders nothing for laps when every metric comes from the file', () => {
    const { container } = renderNote('laps', check(['speed_ms'], 'file', 'file', 'file'))
    expect(container).toBeEmptyDOMElement()
  })
})
