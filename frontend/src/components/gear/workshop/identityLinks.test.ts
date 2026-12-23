import { describe, expect, it } from 'vitest'
import { cleanLinks, linksProblem, linkText, webLink } from './identityLinks'

describe('identity links', () => {
  it('accepts complete http and https addresses only', () => {
    expect(webLink('https://shop.example/bikes/ridge.html')?.href).toBe('https://shop.example/bikes/ridge.html')
    expect(webLink(' http://shop.example ')).toBeTruthy()
    for (const url of ['javascript:alert(1)', 'ftp://shop.example', 'shop.example/bikes', 'data:text/html,x', ''])
      expect(webLink(url)).toBeUndefined()
    expect(webLink(`https://shop.example/${'a'.repeat(2048)}`)).toBeUndefined()
  })

  it('cleans entered rows and reports the first problem', () => {
    expect(
      cleanLinks([
        { url: ' https://shop.example ', label: ' ' },
        { url: '', label: '' },
      ]),
    ).toEqual([{ url: 'https://shop.example' }])
    expect(linksProblem([{ url: 'https://shop.example' }, { url: '', label: 'Shop' }])).toEqual({
      problem: 'url',
      index: 1,
    })
    expect(linksProblem([{ url: 'https://shop.example', label: 'x'.repeat(81) }])).toEqual({
      problem: 'label',
      index: 0,
    })
    expect(linksProblem(Array.from({ length: 11 }, () => ({ url: 'https://shop.example' })))).toEqual({
      problem: 'count',
    })
    expect(linksProblem([{ url: 'https://shop.example', label: 'Shop' }])).toBeUndefined()
  })

  it('shows the label, else the address without its scheme', () => {
    expect(linkText({ url: 'https://shop.example/bikes/ridge.html', label: 'Bought here' })).toBe('Bought here')
    expect(linkText({ url: 'https://shop.example/bikes/ridge.html' })).toBe('shop.example/bikes/ridge.html')
    expect(linkText({ url: 'https://shop.example/' })).toBe('shop.example')
  })
})
