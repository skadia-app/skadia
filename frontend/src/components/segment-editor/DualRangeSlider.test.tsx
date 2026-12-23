import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useRangeBrush, type IndexRange } from '@/hooks/useRangeBrush'
import { DualRangeSlider } from './DualRangeSlider'

const onCommit = vi.fn()

/** 1000 pixels wide for the values 0 to 100. */
function Slider({ initial }: { initial: IndexRange }) {
  const [range, setRange] = useState(initial)
  const { moveEnd } = useRangeBrush({ totalPoints: 101, range, onChange: setRange })
  return <DualRangeSlider max={100} range={range} onMove={moveEnd} onCommit={onCommit} />
}

const values = () => screen.getAllByRole('slider').map(thumb => Number(thumb.getAttribute('aria-valuenow')))

describe('DualRangeSlider', () => {
  beforeEach(() => {
    onCommit.mockClear()
    Element.prototype.setPointerCapture = vi.fn()
    vi.spyOn(Element.prototype, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 1000, 44))
  })

  it('moves the pressed thumb by the way of the finger and reports the end once', () => {
    render(<Slider initial={[20, 60]} />)
    const [start] = screen.getAllByRole('slider')
    // 15 pixels beside its centre.
    fireEvent.pointerDown(start, { clientX: 215 })
    fireEvent.pointerMove(start, { clientX: 215 })
    expect(values()).toEqual([20, 60])
    fireEvent.pointerMove(start, { clientX: 315 })
    expect(values()).toEqual([30, 60])
    expect(onCommit).not.toHaveBeenCalled()
    fireEvent.lostPointerCapture(start)
    expect(onCommit).toHaveBeenCalledExactlyOnceWith([30, 60])

    fireEvent.pointerMove(start, { clientX: 500 })
    expect(values()).toEqual([30, 60])
  })

  it('moves the nearer thumb when both lie below the finger', () => {
    render(<Slider initial={[50, 51]} />)
    const [, end] = screen.getAllByRole('slider')
    fireEvent.pointerDown(end, { clientX: 495 })
    fireEvent.pointerMove(end, { clientX: 295 })
    expect(values()).toEqual([30, 51])
  })

  it('follows only the finger that pressed first', () => {
    render(<Slider initial={[20, 60]} />)
    const [start] = screen.getAllByRole('slider')
    fireEvent.pointerDown(start, { clientX: 200, pointerId: 1 })
    fireEvent.pointerDown(start, { clientX: 210, pointerId: 2 })
    fireEvent.pointerMove(start, { clientX: 400, pointerId: 2 })
    fireEvent.lostPointerCapture(start, { pointerId: 2 })
    expect(values()).toEqual([20, 60])
    expect(onCommit).not.toHaveBeenCalled()
    fireEvent.pointerMove(start, { clientX: 300, pointerId: 1 })
    fireEvent.lostPointerCapture(start, { pointerId: 1 })
    expect(onCommit).toHaveBeenCalledExactlyOnceWith([30, 60])
  })

  it('stops at the other thumb and at the ends', () => {
    render(<Slider initial={[20, 60]} />)
    const [start, end] = screen.getAllByRole('slider')
    fireEvent.pointerDown(start, { clientX: 200 })
    fireEvent.pointerMove(start, { clientX: 900 })
    expect(values()).toEqual([59, 60])
    fireEvent.pointerMove(start, { clientX: -100 })
    expect(values()).toEqual([0, 60])
    fireEvent.lostPointerCapture(start)
    fireEvent.keyDown(start, { key: 'ArrowLeft' })
    expect(onCommit).toHaveBeenLastCalledWith([0, 60])
    fireEvent.keyDown(end, { key: 'ArrowRight', shiftKey: true })
    expect(onCommit).toHaveBeenLastCalledWith([0, 70])
  })
})
