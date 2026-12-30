import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import RangePresetBar from '../RangePresetBar'

describe('RangePresetBar with its calendar', () => {
  const onChange = vi.fn()
  const custom = () => screen.getByRole('button', { name: 'Benutzerdefiniert' })
  const calendars = () => screen.queryAllByRole('grid')
  const day = (index: number) =>
    screen.getAllByRole('gridcell').flatMap(cell => [...cell.querySelectorAll('button')])[index]

  beforeEach(async () => {
    onChange.mockClear()
    render(
      <>
        <RangePresetBar
          presets={[{ value: '30d', label: '30 Tage' }, { value: 'custom' }]}
          value="30d"
          onChange={onChange}
        />
        <input aria-label="elsewhere" />
      </>,
    )
    await userEvent.click(custom())
    expect(calendars()).toHaveLength(2)
  })

  it.each([
    ['Escape', () => fireEvent.keyDown(document.body, { key: 'Escape' })],
    ['the close button', () => userEvent.click(screen.getByRole('button', { name: 'Schließen' }))],
    [
      'a complete period',
      async () => {
        await userEvent.click(day(3))
        await userEvent.click(day(8))
        expect(onChange).toHaveBeenCalledOnce()
      },
    ],
    ['a shortcut', () => userEvent.click(screen.getByRole('button', { name: 'Dieses Jahr' }))],
  ])('returns the focus to the custom button after %s', async (_, close) => {
    day(0).focus()
    await close()
    expect(calendars()).toHaveLength(0)
    expect(custom()).toHaveFocus()
  })

  it('leaves the focus where a click elsewhere puts it', async () => {
    await userEvent.click(screen.getByLabelText('elsewhere'))
    expect(calendars()).toHaveLength(0)
    expect(screen.getByLabelText('elsewhere')).toHaveFocus()
  })

  it('closes with a second click on the custom button and opens with a third', async () => {
    await userEvent.click(custom())
    expect(calendars()).toHaveLength(0)
    await userEvent.click(custom())
    expect(calendars()).toHaveLength(2)
  })
})
