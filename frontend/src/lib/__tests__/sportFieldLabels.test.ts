import { describe, expect, it } from 'vitest'

import { cyclesLabel, fieldLabel, fieldUnit, formatSpeedValue, swimStrokeLabel } from '../sportFieldLabels'

describe('sportFieldLabels i18n', () => {
  it('localizes representative sport-specific field labels without changing units or keys', () => {
    expect(fieldLabel('cadence', 'cycling')).toBe('Trittfrequenz')
    expect(fieldLabel('cadence', 'cycling', 'en')).toBe('Cadence')
    expect(fieldLabel('speed', 'running', 'en')).toBe('Pace')
    expect(fieldLabel('power', 'running', 'en')).toBe('Running power')
    expect(cyclesLabel('swimming', 'en')).toBe('Strokes')
  })

  it('localizes fixed labels and swim strokes', () => {
    expect(fieldLabel('temperature', 'cycling', 'en')).toBe('Temperature')
    expect(fieldLabel('torqueEffectivenessL', 'cycling', 'fr')).toBe('Efficacité du couple gauche')
    expect(swimStrokeLabel('breaststroke', 'it')).toBe('Rana')
    expect(swimStrokeLabel('unknown_stroke', 'es')).toBe('unknown_stroke')
  })

  it('formats user-facing speed and pace in the user units', () => {
    const imperial = { units: 'imperial' as const, locale: 'en-US' }

    expect(formatSpeedValue(10, 'cycling', 'speed', imperial)).toBe('22.4 mph')
    expect(formatSpeedValue(1609.344 / 600, 'running', 'pace', imperial)).toBe('10:00 min/mi')
    expect(fieldUnit('speed', 'cycling', imperial)).toBe('mph')
    expect(fieldUnit('speed', 'running', imperial)).toBe('min/mi')
  })

  it('names the units of altitude, step length, travel range, and depth in the user units', () => {
    const imperial = { units: 'imperial' as const, locale: 'en-US' }

    expect(fieldUnit('altitude', 'cycling', imperial)).toBe('ft')
    expect(fieldUnit('stepLength', 'running', imperial)).toBe('ft')
    expect(fieldUnit('travelRange', 'cycling', imperial)).toBe('mi')
    expect(fieldUnit('depth', 'diving', imperial)).toBe('ft')
  })

  it('names the unit of activity temperatures in the user units', () => {
    const imperial = { units: 'imperial' as const, locale: 'en-US' }

    expect(fieldUnit('temperature', 'cycling', imperial)).toBe('°F')
    expect(fieldUnit('coreTemperature', 'running', imperial)).toBe('°F')
  })
})
