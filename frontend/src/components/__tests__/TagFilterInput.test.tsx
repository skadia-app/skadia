import '@testing-library/jest-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { fetchTags } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import TagFilterInput from '../TagFilterInput'

vi.mock('@/api/tags', () => ({ fetchTags: vi.fn() }))
// jsdom has no scrollIntoView, which the open list calls.
Element.prototype.scrollIntoView = vi.fn()

it('offers only tags with an id and passes on their translated name', async () => {
  await i18n.changeLanguage('en')
  vi.mocked(fetchTags).mockResolvedValue([
    { id: 'commute', name: 'Pendeln', color: '#3b82f6', is_system: true, system_code: 'is_commute', activity_count: 2 },
    { id: '', name: 'Orphan tag', color: '#999999', is_system: false, activity_count: 1 },
  ] as Awaited<ReturnType<typeof fetchTags>>)
  const onChange = vi.fn()
  render(
    <QueryClientProvider client={new QueryClient()}>
      <TagFilterInput value={[]} onChange={onChange} />
    </QueryClientProvider>,
  )

  fireEvent.focus(screen.getByRole('textbox'))
  fireEvent.click(await screen.findByRole('button', { name: /Commute/ }))
  expect(onChange).toHaveBeenCalledWith([{ id: 'commute', name: 'Commute', color: '#3b82f6', state: 'include' }])
  expect(screen.queryByText('Orphan tag')).toBeNull()
})
