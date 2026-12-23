import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { beforeEach, describe, expect, it } from 'vitest'
import type { WorkshopLink } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { IdentityCodeFields, LinkList, LinksEditor } from './IdentityExtras'

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('LinkList', () => {
  it('opens web links in a new tab without handing over the page and leaves other addresses as text', () => {
    render(
      <LinkList
        links={[{ url: 'https://shop.example/bikes/ridge.html', label: 'Bought here' }, { url: 'javascript:alert(1)' }]}
      />,
    )
    const link = screen.getByRole('link', { name: /Bought here/ })
    expect(link).toHaveAttribute('href', 'https://shop.example/bikes/ridge.html')
    expect(link).toHaveAttribute('target', '_blank')
    expect(link).toHaveAttribute('rel', 'noopener noreferrer')
    expect(screen.getAllByRole('link')).toHaveLength(1)
    expect(screen.getByText('javascript:alert(1)')).toBeInTheDocument()
  })

  it('shows nothing without links', () => {
    const { container } = render(<LinkList links={[]} />)
    expect(container).toBeEmptyDOMElement()
  })
})

describe('LinksEditor', () => {
  function Harness({ initial = [] as WorkshopLink[] }) {
    const [links, setLinks] = useState(initial)
    return (
      <form aria-label="form">
        <LinksEditor links={links} onChange={setLinks} inputClass="" />
        <output>{JSON.stringify(links)}</output>
      </form>
    )
  }

  it('adds, edits and removes links and marks addresses that are no web links', () => {
    render(<Harness />)
    fireEvent.click(screen.getByRole('button', { name: 'Add link' }))
    const url = screen.getByLabelText('Address') as HTMLInputElement
    fireEvent.change(url, { target: { value: 'ftp://shop.example' } })
    expect(url.validity.valid).toBe(false)
    expect(screen.getByText(/complete address/)).toBeInTheDocument()
    fireEvent.change(url, { target: { value: 'https://shop.example' } })
    fireEvent.change(screen.getByLabelText('Label (optional)'), { target: { value: 'Shop' } })
    expect(url.validity.valid).toBe(true)
    expect(screen.getByRole('status')).toHaveTextContent('[{"url":"https://shop.example","label":"Shop"}]')
    fireEvent.click(screen.getByRole('button', { name: 'Remove link' }))
    expect(screen.getByRole('status')).toHaveTextContent('[]')
  })

  it('stops offering more links at the limit', () => {
    render(<Harness initial={Array.from({ length: 10 }, (_, i) => ({ url: `https://shop.example/${i}` }))} />)
    expect(screen.queryByRole('button', { name: 'Add link' })).toBeNull()
    expect(screen.getByText('At most 10 links.')).toBeInTheDocument()
  })
})

describe('IdentityCodeFields', () => {
  it('blocks a trade item number with a wrong check digit', () => {
    function Harness() {
      const [attributes, setAttributes] = useState<Record<string, unknown>>({})
      return (
        <IdentityCodeFields
          keys={['gtin', 'manufacturer_part_number']}
          attributes={attributes}
          onChange={setAttributes}
          inputClass=""
        />
      )
    }
    render(<Harness />)
    const gtin = screen.getByLabelText('EAN/GTIN') as HTMLInputElement
    fireEvent.change(gtin, { target: { value: '4006381333932' } })
    expect(gtin.validity.valid).toBe(false)
    expect(screen.getByText(/check digit/)).toBeInTheDocument()
    fireEvent.change(gtin, { target: { value: '4006381333931' } })
    expect(gtin.validity.valid).toBe(true)
    expect(screen.queryByText(/check digit/)).toBeNull()
  })
})
