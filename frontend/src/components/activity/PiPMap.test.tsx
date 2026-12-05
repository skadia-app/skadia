import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import '@/i18n/i18n'
import type { StreamPoint } from '@/api/types'
import { PiPMap } from './PiPMap'

const syntheticStreams: StreamPoint[] = [
  { lat: 47.0, lng: 11.0 },
  { lat: 47.01, lng: 11.01 },
  { lat: 47.02, lng: 11.02 },
] as StreamPoint[]

describe('PiPMap', () => {
  it('returns null when visible is false or fewer than 2 GPS points exist', () => {
    const { container: hidden } = render(
      <PiPMap
        streams={syntheticStreams}
        sportType="cycling"
        hoverIndex={null}
        visible={false}
        onClickScrollToMap={vi.fn()}
      />,
    )
    expect(hidden.firstChild).toBeNull()

    const { container: singlePoint } = render(
      <PiPMap
        streams={[syntheticStreams[0]]}
        sportType="cycling"
        hoverIndex={null}
        visible={true}
        onClickScrollToMap={vi.fn()}
      />,
    )
    expect(singlePoint.firstChild).toBeNull()
  })

  it('renders visible SVG track, triggers scroll callback, and hides after dismiss', () => {
    const onScroll = vi.fn()
    const { container } = render(
      <PiPMap
        streams={syntheticStreams}
        sportType="cycling"
        hoverIndex={1}
        visible={true}
        onClickScrollToMap={onScroll}
      />,
    )

    const preview = container.querySelector('[role="button"]') as HTMLElement
    expect(preview).not.toBeNull()
    expect(preview.getAttribute('aria-hidden')).toBeNull()
    expect(container.querySelector('polyline')).not.toBeNull()

    fireEvent.click(preview)
    expect(onScroll).toHaveBeenCalledTimes(1)

    const closeBtn = screen.getByText('×')
    fireEvent.click(closeBtn)
    expect(onScroll).toHaveBeenCalledTimes(1)
    expect(container.firstChild).toBeNull()
  })
})
