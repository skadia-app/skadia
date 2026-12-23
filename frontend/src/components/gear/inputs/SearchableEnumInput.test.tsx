import { render, screen, fireEvent } from '@testing-library/react'
import '@testing-library/jest-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import SearchableEnumInput from '@/components/gear/inputs/SearchableEnumInput'
import type { OptionValue } from '@/lib/generatedGearSchema'
import { i18n } from '@/i18n/i18n'

const OPTIONS: OptionValue[] = [
  { key: 'aluminum', labelDe: 'Aluminium' },
  { key: 'carbon', labelDe: 'Carbon' },
  { key: 'steel', labelDe: 'Stahl' },
  { key: 'titanium', labelDe: 'Titan' },
]

describe('SearchableEnumInput', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('uses a derived display label before schema labels', async () => {
    await i18n.changeLanguage('en')
    const options: (OptionValue & { displayLabel: string })[] = [
      {
        key: 'carbon',
        labelDe: 'Carbon',
        labels: { de: 'Carbon', en: 'Carbon fiber' },
        displayLabel: 'Recommended: Carbon fiber',
      },
    ]

    render(<SearchableEnumInput id="test" value="" options={options} onChange={vi.fn()} />)
    fireEvent.focus(screen.getByRole('combobox'))

    expect(screen.getByText('Recommended: Carbon fiber')).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'Carbon fiber' })).not.toBeInTheDocument()
  })

  it('uses the schema label for selected values when a display label exists', async () => {
    await i18n.changeLanguage('en')
    const options: (OptionValue & { displayLabel: string })[] = [
      {
        key: 'carbon',
        labelDe: 'Carbon',
        labels: { de: 'Carbon', en: 'Carbon fiber' },
        displayLabel: 'Recommended: Carbon fiber',
      },
    ]

    render(<SearchableEnumInput id="test" value="carbon" options={options} onChange={vi.fn()} />)

    expect(screen.getByRole('combobox')).toHaveValue('Carbon fiber')
  })

  it('finds options by hidden keywords and shows the detail that tells equal names apart', () => {
    const options = [
      { key: 'personal.1', labelDe: 'Breite', detail: 'Millimeter · Felge', keywords: ['Laufrad'] },
      { key: 'personal.2', labelDe: 'Breite', detail: 'Millimeter · Lenker', keywords: ['Cockpit'] },
    ]
    render(<SearchableEnumInput id="test" value="" options={options} onChange={vi.fn()} />)
    const input = screen.getByRole('combobox')
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: 'laufrad' } })
    expect(screen.getAllByRole('option').map(option => option.textContent)).toEqual(['BreiteMillimeter · Felge'])
    fireEvent.change(input, { target: { value: 'personal' } })
    expect(screen.queryByRole('option')).not.toBeInTheDocument()
  })

  it('TestRendersAllOptionsInitially', () => {
    render(<SearchableEnumInput id="test" value="" options={OPTIONS} onChange={vi.fn()} />)
    fireEvent.focus(screen.getByRole('combobox'))
    expect(screen.getByText('Aluminium')).toBeInTheDocument()
    expect(screen.getByText('Carbon')).toBeInTheDocument()
    expect(screen.getByText('Stahl')).toBeInTheDocument()
    expect(screen.getByText('Titan')).toBeInTheDocument()
  })

  it('TestFiltersOptionsByQuery', () => {
    render(<SearchableEnumInput id="test" value="" options={OPTIONS} onChange={vi.fn()} />)
    const input = screen.getByRole('combobox')
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: 'al' } })
    // 'al' matches 'Aluminium' (contains 'al')
    expect(screen.getByText('Aluminium')).toBeInTheDocument()
    // 'Carbon', 'Stahl', 'Titan' do not contain 'al' (case-insensitive: Stahl does contain 'al' in German)
    // Actually 'Stahl' contains 'ahl' and not 'al' - verify: S-t-a-h-l, yes 'ta' then 'ah' — 'Stahl'.toLowerCase() = 'stahl' contains 'al'? 'stahl'.includes('al') = true (st-a-hl, no: s-t-a-h-l → 'sta','tah','ahl' — 'al' is not in 'stahl'). Let's use 'arb' to match Carbon
    // Rerun check: filter on 'arb' - matches Carbon
    fireEvent.change(input, { target: { value: 'arb' } })
    expect(screen.getByText('Carbon')).toBeInTheDocument()
    expect(screen.queryByText('Aluminium')).not.toBeInTheDocument()
    expect(screen.queryByText('Stahl')).not.toBeInTheDocument()
  })

  it('TestSelectingOptionFiresOnChangeWithKey', () => {
    const onChange = vi.fn()
    render(<SearchableEnumInput id="test" value="" options={OPTIONS} onChange={onChange} />)
    fireEvent.focus(screen.getByRole('combobox'))
    fireEvent.click(screen.getByText('Carbon'))
    expect(onChange).toHaveBeenCalledWith('carbon')
  })

  it('TestFreeTextSubmittedAsCustomValueIfAllowed', () => {
    const onChange = vi.fn()
    render(<SearchableEnumInput id="test" value="" options={OPTIONS} onChange={onChange} allowFreeText />)
    const input = screen.getByRole('combobox')
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: 'Bamboo' } })
    // Custom option should appear
    expect(screen.getByText('„Bamboo“ verwenden')).toBeInTheDocument()
    fireEvent.click(screen.getByText('„Bamboo“ verwenden'))
    expect(onChange).toHaveBeenCalledWith('Bamboo')
  })

  it('TestFreeTextRejectedWhenStrictEnum', () => {
    const onChange = vi.fn()
    render(<SearchableEnumInput id="test" value="" options={OPTIONS} onChange={onChange} allowFreeText={false} />)
    const input = screen.getByRole('combobox')
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: 'Bamboo' } })
    // No custom option should appear
    expect(screen.queryByText('„Bamboo“ verwenden')).not.toBeInTheDocument()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('TestKeyboardNavigationArrowsAndEnter', () => {
    const onChange = vi.fn()
    render(<SearchableEnumInput id="test" value="" options={OPTIONS} onChange={onChange} />)
    const input = screen.getByRole('combobox')
    fireEvent.focus(input)
    // Arrow down to first option
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    // Arrow down again to second option
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    // Press Enter — should select second option (index 1 = carbon)
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(onChange).toHaveBeenCalledWith('carbon')
  })

  it('takes a typed option over once the pressed button is released, so that it does not move away', () => {
    const onChange = vi.fn()
    render(
      <>
        <SearchableEnumInput id="test" value="" options={OPTIONS} onChange={onChange} />
        <button type="button">Speichern</button>
      </>,
    )
    const save = screen.getByRole('button', { name: 'Speichern' })
    const input = screen.getByRole('combobox')
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: 'Carbon' } })
    fireEvent.mouseDown(save)
    fireEvent.blur(input, { relatedTarget: save })
    expect(onChange).not.toHaveBeenCalled()
    fireEvent.mouseUp(save)
    expect(onChange).toHaveBeenCalledExactlyOnceWith('carbon')
  })

  it('takes over the plain name of an option shown with synonyms, but not a name two options share', () => {
    const onChange = vi.fn()
    const options = [
      { key: 'bike.cassette', labelDe: 'Kassette', displayLabel: 'Kassette · Zahnkranz' },
      { key: 'personal.1', labelDe: 'Klingel' },
      { key: 'personal.2', labelDe: 'Klingel' },
    ]
    render(<SearchableEnumInput id="test" value="" options={options} onChange={onChange} />)
    const input = screen.getByRole('combobox')
    for (const value of ['Klingel', 'kassette']) {
      fireEvent.focus(input)
      fireEvent.change(input, { target: { value } })
      fireEvent.blur(input)
    }
    expect(onChange).toHaveBeenCalledExactlyOnceWith('bike.cassette')
  })

  it('leads with the best match and keeps options of one heading together', () => {
    const option = (key: string, displayLabel: string, heading: string) => ({
      key,
      labelDe: displayLabel,
      displayLabel,
      heading,
    })
    const options = [
      option('clamp', 'Klemme für Sattelstütze', 'Anbau'),
      option('bag', 'Tasche', 'Anbau'),
      option('sattel.cover', 'Bezug', 'Sitz'),
      option('post', 'Sattelstütze', 'Sitz'),
      option('saddle', 'Sattel', 'Sitz'),
    ]
    render(<SearchableEnumInput id="test" value="" options={options} onChange={vi.fn()} />)
    fireEvent.focus(screen.getByRole('combobox'))
    fireEvent.change(screen.getByRole('combobox'), { target: { value: 'sattel' } })
    expect(screen.getAllByRole('option').map(item => item.textContent)).toEqual([
      'Sattel',
      'Sattelstütze',
      'Bezug',
      'Klemme für Sattelstütze',
    ])
    expect(screen.getAllByRole('presentation').map(item => item.textContent)).toEqual(['Sitz', 'Anbau'])
  })

  it('lists options below their heading and finds them by it', () => {
    const grouped = [
      { ...OPTIONS[0], heading: 'Metals' },
      { ...OPTIONS[1], heading: 'Fibres' },
    ]
    render(<SearchableEnumInput id="test" value="" options={grouped} onChange={vi.fn()} />)
    const input = screen.getByRole('combobox')
    fireEvent.focus(input)
    expect(screen.getByText('Metals')).toBeInTheDocument()
    fireEvent.change(input, { target: { value: 'fibre' } })
    expect(screen.getAllByRole('option')).toHaveLength(1)
    expect(screen.queryByText('Metals')).not.toBeInTheDocument()
  })
})
