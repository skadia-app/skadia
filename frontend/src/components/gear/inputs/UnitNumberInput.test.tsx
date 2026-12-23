import { render, screen, fireEvent } from '@testing-library/react'
import '@testing-library/jest-dom'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'

import UnitNumberInput, { type UnitNumberValue } from '@/components/gear/inputs/UnitNumberInput'

describe('UnitNumberInput', () => {
  it('TestRendersValueAndUnitDropdown', () => {
    render(
      <UnitNumberInput id="test" value={{ value: 140, unit: 'mm' }} allowedUnits={['mm', 'in']} onChange={vi.fn()} />,
    )
    expect(screen.getByDisplayValue('140')).toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: 'Einheit' })).toHaveValue('mm')
  })

  it('TestSingleUnitRendersAsLabelOnly', () => {
    render(<UnitNumberInput id="test" value={{ value: 100, unit: 'mm' }} allowedUnits={['mm']} onChange={vi.fn()} />)
    // No combobox for unit — it's a span
    expect(screen.queryByRole('combobox', { name: 'Einheit' })).not.toBeInTheDocument()
    expect(screen.getByText('mm')).toBeInTheDocument()
  })

  it('TestEmitsValueObjectOnChange', () => {
    const onChange = vi.fn()
    render(
      <UnitNumberInput id="test" value={{ value: 100, unit: 'mm' }} allowedUnits={['mm', 'in']} onChange={onChange} />,
    )
    fireEvent.change(screen.getByRole('textbox'), { target: { value: '150' } })
    expect(onChange).toHaveBeenCalledWith({ value: 150, unit: 'mm' })
  })

  it('TestRejectsNonNumericInput', () => {
    const onChange = vi.fn()
    render(<UnitNumberInput id="test" value={{ value: 100, unit: 'mm' }} allowedUnits={['mm']} onChange={onChange} />)
    fireEvent.change(screen.getByRole('textbox'), { target: { value: 'abc' } })
    expect(onChange).toHaveBeenCalledWith({ value: null, unit: 'mm' })
  })

  it('reads a decimal comma and negative numbers', () => {
    const onChange = vi.fn()
    render(<UnitNumberInput id="test" value={null} allowedUnits={['deg']} onChange={onChange} />)
    fireEvent.change(screen.getByRole('textbox'), { target: { value: '-6,5' } })
    expect(onChange).toHaveBeenCalledWith({ value: -6.5, unit: 'deg' })
    expect(screen.getByText('°')).toBeInTheDocument()
  })

  function Field({ start, units }: { start: UnitNumberValue; units: string[] }) {
    const [value, setValue] = useState(start)
    return (
      <>
        <UnitNumberInput id="test" value={value} allowedUnits={units} onChange={setValue} />
        <output aria-label="stored" role="presentation">
          {JSON.stringify(value)}
        </output>
      </>
    )
  }
  const switchTo = (unit: string) =>
    fireEvent.change(screen.getByRole('combobox', { name: 'Einheit' }), { target: { value: unit } })
  const stored = () => JSON.parse(document.querySelector('output')!.textContent!)

  it('converts the value with the unit and returns to the entered number', () => {
    render(<Field start={{ value: 140, unit: 'mm' }} units={['mm', 'in']} />)
    switchTo('in')
    expect(screen.getByRole('textbox')).toHaveValue('5,512')
    expect(stored().value * 25.4).toBeCloseTo(140, 9)
    switchTo('mm')
    expect(stored()).toEqual({ value: 140, unit: 'mm' })
  })

  it('asks for the value again when units do not convert', () => {
    render(<Field start={{ value: 12, unit: 'mm' }} units={['mm', 'deg']} />)
    switchTo('deg')
    expect(stored()).toEqual({ value: null, unit: 'deg' })
    expect(screen.getByRole('status')).toHaveTextContent('Gib ihn in ° neu ein')
    fireEvent.change(screen.getByRole('textbox'), { target: { value: '3' } })
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })
})
