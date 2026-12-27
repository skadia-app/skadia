import '@testing-library/jest-dom/vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { DifficultyBadge } from './DifficultyBadge'

describe('DifficultyBadge', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  afterEach(() => {
    cleanup()
  })

  it('exposes the difficulty color label to screen readers alongside scale badges', () => {
    render(<DifficultyBadge color="red" sac="T2" mtb="S1" />)
    expect(screen.getByRole('img', { name: 'Rot' })).toBeInTheDocument()
    expect(screen.getByText('T2')).toBeInTheDocument()
    expect(screen.getByText('S1')).toBeInTheDocument()
  })

  it('renders nothing when no color or scale is provided', () => {
    const { container } = render(<DifficultyBadge />)
    expect(container).toBeEmptyDOMElement()
  })
})
