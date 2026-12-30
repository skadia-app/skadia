import { describe, it, expect, vi } from 'vitest'
import { createRef, useState } from 'react'
import { render, screen, fireEvent } from '@testing-library/react'
import DateRangePicker from './DateRangePicker'
import { ModalShell } from './ui/ModalShell'

describe('DateRangePicker (react-day-picker v10)', () => {
  it('renders two calendar months with custom MonthYearCaption and navigates months', () => {
    const onChange = vi.fn()
    render(<DateRangePicker dateFrom="2026-05-01" dateTo="2026-05-10" onChange={onChange} defaultOpen />)

    const nextButtons = screen.getAllByRole('button', { name: /next|nächst/i })
    const prevButtons = screen.getAllByRole('button', { name: /prev|vorher/i })
    expect(nextButtons.length).toBeGreaterThanOrEqual(2)
    expect(prevButtons.length).toBeGreaterThanOrEqual(2)

    const getDisplayedMonths = () => screen.getAllByRole('grid').map(grid => grid.getAttribute('aria-label') ?? '')

    const initialMonths = getDisplayedMonths()
    expect(initialMonths).toHaveLength(2)

    // Next month advances displayed captions via useDayPicker().goToMonth()
    fireEvent.click(nextButtons[0])
    const afterNext = getDisplayedMonths()
    expect(afterNext).not.toEqual(initialMonths)

    // Previous month returns to initial months
    fireEvent.click(screen.getAllByRole('button', { name: /prev|vorher/i })[0])
    expect(getDisplayedMonths()).toEqual(initialMonths)
  })

  const days = () =>
    screen
      .getAllByRole('gridcell')
      .map(cell => cell.querySelector('button'))
      .filter((btn): btn is HTMLButtonElement => btn !== null && !btn.disabled)
  const trigger = () => screen.getByRole('button', { expanded: screen.queryAllByRole('grid').length > 0 })
  const DAY = /^\d{4}-\d{2}-\d{2}$/

  it('stays open after the first day and passes on the complete period', () => {
    const onChange = vi.fn()
    render(<DateRangePicker dateFrom="2026-05-01" dateTo="2026-05-10" onChange={onChange} />)
    fireEvent.click(trigger())
    fireEvent.click(days()[19])
    expect(onChange).not.toHaveBeenCalled()
    expect(screen.getAllByRole('grid')).toHaveLength(2)
    fireEvent.click(days()[14])
    expect(onChange).toHaveBeenCalledExactlyOnceWith(expect.stringMatching(/-15$/), expect.stringMatching(/-20$/))
    expect(screen.queryAllByRole('grid')).toHaveLength(0)
    expect(trigger()).toHaveFocus()
  })

  it('selects a single day with a second click on it', () => {
    const onChange = vi.fn()
    render(<DateRangePicker dateFrom="" dateTo="" onChange={onChange} defaultOpen />)
    fireEvent.click(days()[4])
    fireEvent.click(days()[4])
    expect(onChange).toHaveBeenCalledTimes(1)
    const [from, to] = onChange.mock.calls[0]
    expect(from).toMatch(DAY)
    expect(to).toBe(from)
  })

  it('begins a new period on a single day that is already set', () => {
    const onChange = vi.fn()
    function Picker() {
      const [period, setPeriod] = useState(['2026-05-10', '2026-05-10'])
      return (
        <DateRangePicker
          dateFrom={period[0]}
          dateTo={period[1]}
          onChange={(...next) => {
            onChange(...next)
            setPeriod(next)
          }}
        />
      )
    }
    vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-05-20T12:00:00Z') })
    try {
      render(<Picker />)
      const pick = (...indexes: number[]) => {
        fireEvent.click(trigger())
        for (const index of indexes) fireEvent.click(days()[index])
      }
      pick(9)
      expect(onChange).not.toHaveBeenCalled()
      fireEvent.click(days()[14])
      expect(onChange).toHaveBeenLastCalledWith('2026-05-10', '2026-05-15')
      pick(14, 14)
      expect(onChange).toHaveBeenLastCalledWith('2026-05-15', '2026-05-15')
      pick(14, 14)
      expect(onChange).toHaveBeenLastCalledWith('2026-05-15', '2026-05-15')
      expect(onChange).toHaveBeenCalledTimes(3)
    } finally {
      vi.useRealTimers()
    }
  })

  it('completes a period that has only a start', () => {
    const onChange = vi.fn()
    render(<DateRangePicker dateFrom="2026-05-03" dateTo="" onChange={onChange} defaultOpen />)
    fireEvent.click(screen.getAllByRole('button', { name: /vorher/i })[0])
    fireEvent.click(days()[0])
    const [from, to] = onChange.mock.calls[0]
    expect([from, to].sort()).toEqual([from, to])
    expect([from, to]).toContain('2026-05-03')
  })

  it('forgets a first day when it is closed', () => {
    const onChange = vi.fn()
    render(<DateRangePicker dateFrom="2026-05-01" dateTo="2026-05-10" onChange={onChange} />)
    fireEvent.click(trigger())
    fireEvent.click(days()[19])
    fireEvent.click(screen.getByRole('button', { name: 'Schließen' }))
    expect(screen.queryAllByRole('grid')).toHaveLength(0)
    expect(trigger()).toHaveFocus()
    fireEvent.click(trigger())
    fireEvent.click(days()[14])
    expect(onChange).not.toHaveBeenCalled()
  })

  it('resets the period with a button of its own', () => {
    const onChange = vi.fn()
    render(<DateRangePicker dateFrom="2026-05-01" dateTo="2026-05-10" onChange={onChange} />)
    const reset = screen.getByRole('button', { name: 'Datumsfilter zurücksetzen' })
    expect(trigger()).not.toContainElement(reset)
    fireEvent.click(reset)
    expect(onChange).toHaveBeenCalledExactlyOnceWith('', '')
    expect(screen.queryAllByRole('grid')).toHaveLength(0)
    expect(trigger()).toHaveFocus()
  })

  it('tells the parent of a picker without a button when Escape closes it', () => {
    const onClose = vi.fn()
    render(
      <DateRangePicker
        dateFrom=""
        dateTo=""
        onChange={vi.fn()}
        defaultOpen
        openerRef={createRef()}
        align="left"
        onClose={onClose}
      />,
    )
    fireEvent.keyDown(document.body, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(screen.queryAllByRole('grid')).toHaveLength(0)
  })

  it('closes before the dialog around it', () => {
    const closeDialog = vi.fn()
    const { container } = render(
      <ModalShell onClose={closeDialog} ariaLabel="Dialog">
        <DateRangePicker dateFrom="" dateTo="" onChange={vi.fn()} inDialog />
      </ModalShell>,
    )
    const open = () => {
      fireEvent.click(trigger())
      expect(screen.getAllByRole('grid')).toHaveLength(2)
    }
    const expectOnlyCalendarClosed = () => {
      expect(screen.queryAllByRole('grid')).toHaveLength(0)
      expect(closeDialog).not.toHaveBeenCalled()
      expect(trigger()).toHaveFocus()
    }
    // Also when changing the month has moved the focus out of the calendar.
    for (const focused of [days, () => [container.querySelector<HTMLElement>('[tabindex="-1"]')!]]) {
      open()
      const element = focused()[0]
      element.focus()
      fireEvent.keyDown(element, { key: 'Escape' })
      expectOnlyCalendarClosed()
    }
    open()
    // The layer lies in front of the dialog and its backdrop.
    const layer = trigger().closest('.relative')!.querySelector('.fixed.inset-0')!
    fireEvent.mouseDown(layer)
    fireEvent.click(layer)
    expectOnlyCalendarClosed()
    fireEvent.keyDown(trigger(), { key: 'Escape' })
    expect(closeDialog).toHaveBeenCalledTimes(1)
  })
})
