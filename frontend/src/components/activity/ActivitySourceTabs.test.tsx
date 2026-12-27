import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { recordingGroup } from '@/test/recordingGroup'
import ActivitySourceTabs from './ActivitySourceTabs'

describe('ActivitySourceTabs', () => {
  it('keeps all grouped recordings directly selectable', () => {
    const onActiveActivityChange = vi.fn()

    render(
      <MemoryRouter>
        <ActivitySourceTabs
          recordingGroup={recordingGroup(6)}
          activeActivityId="activity-1"
          onActiveActivityChange={onActiveActivityChange}
        />
      </MemoryRouter>,
    )

    for (let i = 1; i <= 6; i++) {
      expect(screen.getByRole('button', { name: `Device ${i}` })).toBeInTheDocument()
    }
    expect(screen.queryByText('+2 Quellen')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Device 6' }))
    expect(onActiveActivityChange).toHaveBeenCalledWith('activity-6')
  })
})
