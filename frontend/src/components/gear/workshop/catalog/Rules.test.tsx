import { useState } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { TaskDefault } from '@/lib/generatedGearSchema'
import { Tasks } from './Rules'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

const saved = vi.fn()
function Editor({ initial }: { initial: TaskDefault[] }) {
  const [tasks, setTasks] = useState(initial)
  return (
    <Tasks
      value={tasks}
      onChange={next => {
        saved(next)
        setTasks(next)
      }}
    />
  )
}

beforeEach(async () => {
  saved.mockClear()
  await i18n.changeLanguage('de')
})

it('takes a reminder for every metric in the unit of its limit', () => {
  render(
    <Editor
      initial={[{ key: 'check', labels: { de: 'Prüfen' }, conditions: [{ metric: 'moving_time_s', limit: 180000 }] }]}
    />,
  )
  const lead = screen.getByRole('textbox', { name: 'Erinnerung vorher (h)' })
  // Typing a fraction passes through zero, which must stay in the field.
  fireEvent.change(lead, { target: { value: '0' } })
  expect(lead).toHaveValue('0')
  expect(saved.mock.lastCall?.[0][0].conditions).toEqual([{ metric: 'moving_time_s', limit: 180000, lead: undefined }])
  fireEvent.change(lead, { target: { value: '0.5' } })
  expect(saved.mock.lastCall?.[0][0].conditions).toEqual([{ metric: 'moving_time_s', limit: 180000, lead: 1800 }])
  fireEvent.blur(lead)
  expect(lead).toHaveValue('0.5')
})
