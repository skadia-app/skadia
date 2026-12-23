import { fireEvent, render, screen } from '@testing-library/react'
import { Link, MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { WorkshopDialog } from './WorkshopDialog'

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

it('names the dialog by its title and closes from the title bar', () => {
  const onClose = vi.fn()
  render(
    <WorkshopDialog title="Swap" onClose={onClose}>
      <input aria-label="Name" />
    </WorkshopDialog>,
  )
  const dialog = screen.getByRole('dialog', { name: 'Swap' })
  expect(dialog.querySelector('.sticky')?.textContent).toContain('Swap')
  fireEvent.click(screen.getByRole('button', { name: 'Close' }))
  expect(onClose).toHaveBeenCalledOnce()
})

it('keeps a long title readable instead of cutting it off', () => {
  render(
    <WorkshopDialog title="Set the common start of the long-distance touring bike" onClose={vi.fn()}>
      <p>Content</p>
    </WorkshopDialog>,
  )
  expect(screen.getByRole('heading').className).not.toContain('truncate')
})

describe('entries that are not saved', () => {
  function open(edited = false) {
    const onClose = vi.fn()
    render(
      <MemoryRouter initialEntries={['/gear']}>
        <WorkshopDialog title="Swap" onClose={onClose} edited={edited}>
          <input aria-label="Name" />
          <input aria-label="Search" type="search" />
          <button type="button" data-edits>
            Move up
          </button>
          <Link to="/activities/ride">Morning ride</Link>
        </WorkshopDialog>
        <Routes>
          <Route path="/activities/ride" element={<p>Ride page</p>} />
          <Route path="*" element={null} />
        </Routes>
      </MemoryRouter>,
    )
    return onClose
  }
  const pressEscape = () => fireEvent.keyDown(screen.getByRole('textbox', { name: 'Name' }), { key: 'Escape' })
  const question = () => screen.queryByText('Discard changes?')

  it('closes at once without a change', () => {
    const onClose = open()
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'chain' } })
    pressEscape()
    expect(onClose).toHaveBeenCalledOnce()
    expect(question()).toBeNull()
  })

  it.each([
    ['Escape', pressEscape],
    ['a click outside', () => fireEvent.click(document.querySelector('.backdrop-blur-sm') as Element)],
    ['the title bar', () => fireEvent.click(screen.getByRole('button', { name: 'Close' }))],
  ])('asks before %s discards a change', (_, leave) => {
    const onClose = open()
    fireEvent.change(screen.getByRole('textbox', { name: 'Name' }), { target: { value: 'New' } })
    leave()
    expect(question()).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Keep editing' }))
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByRole<HTMLInputElement>('textbox', { name: 'Name' }).value).toBe('New')
    leave()
    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    expect(onClose).toHaveBeenCalledOnce()
  })

  it('asks before a link leaves changed entries', () => {
    open()
    fireEvent.click(screen.getByRole('button', { name: 'Move up' }))
    fireEvent.click(screen.getByRole('link'))
    expect(screen.queryByText('Ride page')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    expect(screen.getByText('Ride page')).toBeTruthy()
  })

  it('asks when it opened with entries from elsewhere', () => {
    const onClose = open(true)
    pressEscape()
    expect(onClose).not.toHaveBeenCalled()
    expect(question()).toBeTruthy()
  })
})
