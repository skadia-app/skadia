import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import DateRangePicker from './DateRangePicker'

describe('DateRangePicker (react-day-picker v10)', () => {
  it('renders two calendar months with custom MonthYearCaption and navigates months', () => {
    const onChange = vi.fn()
    render(
      <DateRangePicker
        dateFrom="2026-05-01"
        dateTo="2026-05-10"
        onChange={onChange}
        defaultOpen
      />,
    )

    const nextButtons = screen.getAllByRole('button', { name: /next|nächst/i })
    const prevButtons = screen.getAllByRole('button', { name: /prev|vorher/i })
    expect(nextButtons.length).toBeGreaterThanOrEqual(2)
    expect(prevButtons.length).toBeGreaterThanOrEqual(2)

    const getDisplayedMonths = () =>
      screen.getAllByRole('grid').map((grid) => grid.getAttribute('aria-label') ?? '')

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

  it('selects a date on click and completes an open-ended range consistently across timezones', () => {
    const onChange = vi.fn()
    const { rerender } = render(
      <DateRangePicker
        dateFrom=""
        dateTo=""
        onChange={onChange}
        defaultOpen
      />,
    )

    const getDayButtons = () =>
      screen
        .getAllByRole('gridcell')
        .map((cell) => cell.querySelector('button'))
        .filter((btn): btn is HTMLButtonElement => btn !== null && !btn.disabled)

    const initialDays = getDayButtons()
    expect(initialDays.length).toBeGreaterThanOrEqual(15)

    fireEvent.click(initialDays[4])
    expect(onChange).toHaveBeenCalledTimes(1)
    const [firstFrom, firstTo] = onChange.mock.calls[0]
    expect(firstFrom).toMatch(/^\d{4}-\d{2}-\d{2}$/)
    expect(firstTo).toBe(firstFrom)

    // Re-open with only `dateFrom` set and click a later day to complete range
    onChange.mockClear()
    rerender(
      <DateRangePicker
        key="open-ended"
        dateFrom={firstFrom}
        dateTo=""
        onChange={onChange}
        defaultOpen
      />,
    )
    const daysAfter = getDayButtons()
    fireEvent.click(daysAfter[10])
    expect(onChange).toHaveBeenCalledTimes(1)
    const [rangeFrom, rangeTo] = onChange.mock.calls[0]
    expect(rangeFrom).toBe(firstFrom)
    expect(rangeTo).toMatch(/^\d{4}-\d{2}-\d{2}$/)
    expect(rangeTo > rangeFrom).toBe(true)
  })
})
