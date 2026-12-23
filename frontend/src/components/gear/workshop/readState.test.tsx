import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { LoadMore } from './readState'

vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key }) }))

const pages = { hasNextPage: true, isError: false, isFetchingNextPage: false }

it('loads the next page, and offers a second try with a reason after a failure', () => {
  const fetchNextPage = vi.fn()
  const refetch = vi.fn()
  const view = render(<LoadMore query={{ ...pages, fetchNextPage, refetch }} />)
  fireEvent.click(screen.getByRole('button', { name: 'workshop.parts.loadMore' }))
  expect(fetchNextPage).toHaveBeenCalledOnce()

  view.rerender(<LoadMore query={{ ...pages, isFetchingNextPage: true, fetchNextPage, refetch }} />)
  expect((screen.getByRole('button') as HTMLButtonElement).disabled).toBe(true)

  view.rerender(<LoadMore query={{ ...pages, isError: true, fetchNextPage, refetch }} />)
  expect(screen.getByRole('alert').textContent).toContain('workshop.history.route.loadFailed')
  fireEvent.click(screen.getByRole('button', { name: 'common.retry' }))
  expect(refetch).toHaveBeenCalledOnce()

  view.rerender(<LoadMore query={{ ...pages, hasNextPage: false, fetchNextPage, refetch }} />)
  expect(screen.queryByRole('button')).toBeNull()
})
