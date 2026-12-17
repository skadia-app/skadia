import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { ACCENT_PALETTE, applyAccentColor } from '@/lib/accentColor'
import { buildSkadiaFaviconDataUrl, SkadiaAuthHeader, SkadiaLogo } from './SkadiaLogo'

describe('SkadiaLogo', () => {
  afterEach(() => {
    document.head.querySelector('#skadia-accent-override')?.remove()
    document.head.querySelector('link[rel="icon"]')?.remove()
    document.head.querySelector('meta[name="theme-color"]')?.remove()
  })

  it('renders decorative SVG when no label is provided and img role when labeled', () => {
    const { container, rerender } = render(<SkadiaLogo />)
    const decorative = container.querySelector('svg')
    expect(decorative).toHaveAttribute('aria-hidden', 'true')
    expect(decorative).not.toHaveAttribute('role')

    rerender(<SkadiaLogo label="Skadia" variant="folded-map" />)
    const labeled = screen.getByRole('img', { name: 'Skadia' })
    expect(labeled).not.toHaveAttribute('aria-hidden')
    expect(labeled.querySelectorAll('path').length).toBe(6)
  })

  it('renders SkadiaAuthHeader with heading and optional subtitle', () => {
    render(<SkadiaAuthHeader subtitle="Sign in to your account" />)
    expect(screen.getByRole('heading', { level: 1, name: 'skadia' })).toBeInTheDocument()
    expect(screen.getByText('Sign in to your account')).toBeInTheDocument()
  })

  it('encodes light and dark colors into the favicon data URI and sanitizes invalid hex input', () => {
    const dual = decodeURIComponent(buildSkadiaFaviconDataUrl('#2563EB', '#60A5FA'))
    expect(dual).toContain('svg{color:#2563EB}')
    expect(dual).toContain('@media(prefers-color-scheme:dark){svg{color:#60A5FA}}')

    const sanitized = decodeURIComponent(buildSkadiaFaviconDataUrl('javascript:alert(1)', 'not-a-color'))
    expect(sanitized).toContain('fill="#F97316"')
    expect(sanitized).not.toContain('javascript:')
  })

  it('updates favicon link and theme-color meta when applyAccentColor runs', () => {
    const link = document.createElement('link')
    link.rel = 'icon'
    link.href = '/favicon.svg'
    document.head.appendChild(link)

    const meta = document.createElement('meta')
    meta.name = 'theme-color'
    meta.content = '#F97316'
    document.head.appendChild(meta)

    const blue = ACCENT_PALETTE[1]
    applyAccentColor(blue)

    expect(link.href).toMatch(/^data:image\/svg\+xml,/)
    expect(decodeURIComponent(link.href)).toContain(blue.shade500)
    expect(decodeURIComponent(link.href)).toContain(blue.shade400)
    expect(meta.content).toBe(blue.shade500)
  })
})
