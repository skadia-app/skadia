import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import MarkdownContent from './MarkdownContent'
import ChatMessageList from './chat/ChatMessageList'
import { isAutoLoadableImageSrc } from '@/lib/markdownImages'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

const ORIGIN = window.location.origin

describe('isAutoLoadableImageSrc', () => {
  it('accepts http(s) sources from the own origin', () => {
    expect(isAutoLoadableImageSrc('/assets/logo.png')).toBe(true)
    expect(isAutoLoadableImageSrc('assets/logo.png')).toBe(true)
    expect(isAutoLoadableImageSrc(`${ORIGIN}/assets/logo.png`)).toBe(true)
  })

  it('rejects data: and blob: sources', () => {
    expect(isAutoLoadableImageSrc('data:image/png;base64,iVBORw0KGgo=')).toBe(false)
    expect(isAutoLoadableImageSrc(`blob:${ORIGIN}/0b6c3c1e-1111-4222-8333-944455556666`)).toBe(false)
  })

  it('rejects every other origin and empty sources', () => {
    expect(isAutoLoadableImageSrc('https://img.example.net/a.png')).toBe(false)
    expect(isAutoLoadableImageSrc('http://img.example.net/a.png')).toBe(false)
    expect(isAutoLoadableImageSrc('//img.example.net/a.png')).toBe(false)
    expect(isAutoLoadableImageSrc('https://img.example.net/a.png', 'https://img.example.net')).toBe(true)
    expect(isAutoLoadableImageSrc('')).toBe(false)
    expect(isAutoLoadableImageSrc('   ')).toBe(false)
  })
})

describe('MarkdownContent', () => {
  it('loads an image from the own origin', () => {
    const { container } = render(
      <MarkdownContent locale="de-DE">{'![Track overview](/assets/overview.png)'}</MarkdownContent>,
    )
    const img = container.querySelector('img')
    expect(img).not.toBeNull()
    expect(img?.getAttribute('src')).toBe('/assets/overview.png')
    expect(img).toHaveAttribute('alt', 'Track overview')
  })

  it('shows an image from another server as a link instead of loading it', () => {
    const { container } = render(
      <MarkdownContent locale="de-DE">
        {'Look: ![Summit view](https://img.example.net/view.png "Summit")'}
      </MarkdownContent>,
    )
    expect(container.querySelector('img')).toBeNull()
    const link = screen.getByRole('link', { name: /Summit view/ })
    expect(link).toHaveAttribute('href', 'https://img.example.net/view.png')
    expect(link).toHaveAttribute('target', '_blank')
    expect(link.getAttribute('rel')).toContain('noopener')
    expect(link).toHaveTextContent('https://img.example.net/view.png')
  })

  it('shows the link address when the image has no description', () => {
    const { container } = render(
      <MarkdownContent locale="de-DE">{'![](https://img.example.net/x.png)'}</MarkdownContent>,
    )
    expect(container.querySelector('img')).toBeNull()
    expect(screen.getByRole('link', { name: '(https://img.example.net/x.png)' })).toBeInTheDocument()
  })

  it('renders neither image nor link for data: and blob: sources', () => {
    const { container } = render(
      <MarkdownContent locale="de-DE">
        {`![Inline](data:image/png;base64,iVBORw0KGgo=) ![Local](blob:${ORIGIN}/0b6c3c1e-1111-4222-8333-944455556666)`}
      </MarkdownContent>,
    )
    expect(container.querySelector('img')).toBeNull()
    expect(container.querySelector('a')).toBeNull()
    expect(container).toHaveTextContent('Inline Local')
  })

  it('renders no image and no link for a source it cannot open', () => {
    const { container } = render(<MarkdownContent locale="de-DE">{'![Plan](javascript:alert(1))'}</MarkdownContent>)
    expect(container.querySelector('img')).toBeNull()
    expect(container.querySelector('a')).toBeNull()
    expect(container).toHaveTextContent('Plan')
  })
})

describe('ChatMessageList', () => {
  it('does not load images from other servers in assistant answers', () => {
    const { container } = render(
      <ChatMessageList
        messages={[
          { id: 'u1', role: 'user', content: 'Show me the route' },
          {
            id: 'a1',
            role: 'assistant',
            content: 'Here it is ![route map](https://img.example.net/map.png?id=42) and ![own](/assets/route.png)',
          },
        ]}
      />,
    )
    const sources = [...container.querySelectorAll('img')].map(img => img.getAttribute('src'))
    expect(sources).toEqual(['/assets/route.png'])
    expect(screen.getByRole('link', { name: /route map/ })).toHaveAttribute(
      'href',
      'https://img.example.net/map.png?id=42',
    )
  })
})

describe('dates in the chat', () => {
  const answer = { id: 'a1', role: 'assistant' as const, content: 'Zuletzt am 2026-12-06' }

  it('show in the format of the user without changing the message', () => {
    const { container } = render(
      <ChatMessageList messages={[{ id: 'u1', role: 'user', content: 'Was war am 2026-12-06?' }, answer]} />,
    )
    expect(container).toHaveTextContent('Zuletzt am 06.12.2026')
    expect(container).toHaveTextContent('Was war am 2026-12-06?')
    expect(answer.content).toBe('Zuletzt am 2026-12-06')
  })

  it('change in the last paragraph when the answer is complete', () => {
    const { container, rerender } = render(<ChatMessageList messages={[{ ...answer, isStreaming: true }]} />)
    expect(container).toHaveTextContent('Zuletzt am 2026-12-06')
    rerender(<ChatMessageList messages={[{ ...answer, isStreaming: false }]} />)
    expect(container).toHaveTextContent('Zuletzt am 06.12.2026')
  })
})

describe('Markdown renderers', () => {
  // Packages that turn Markdown or HTML into markup. Only MarkdownContent may
  // use them, so that every Markdown text passes its image handling.
  const RENDERERS = new Set([
    'react-markdown',
    'marked',
    'markdown-it',
    'micromark',
    'mdast-util-to-hast',
    'remark-rehype',
    'remark-html',
    'rehype-stringify',
    'showdown',
    'snarkdown',
  ])
  // Raw HTML inside Markdown would bypass the image handling everywhere.
  const RAW_HTML = new Set(['rehype-raw', 'hast-util-raw'])
  // import … from 'x', import 'x', export … from 'x', import('x'), require('x')
  const SPECIFIER = /(?:\bfrom|\bimport|\bimport\s*\(|\brequire\s*\()\s*['"]([^'"]+)['"]/g
  const packageOf = (specifier: string) =>
    specifier
      .split('/')
      .slice(0, specifier.startsWith('@') ? 2 : 1)
      .join('/')
  const OWNER = 'components/MarkdownContent.tsx'

  const srcDir = path.resolve(process.cwd(), 'src')
  const walk = (dir: string): string[] =>
    readdirSync(dir, { withFileTypes: true }).flatMap(e =>
      e.isDirectory() ? walk(path.join(dir, e.name)) : /\.tsx?$/.test(e.name) ? [path.join(dir, e.name)] : [],
    )
  const sources = walk(srcDir)
    .filter(file => !/\.test\.tsx?$/.test(file))
    .map(file => ({ file: path.relative(srcDir, file), text: readFileSync(file, 'utf8') }))
  const imported = (text: string) => [...text.matchAll(SPECIFIER)].map(m => packageOf(m[1]))

  it('finds imports in every form', () => {
    const text = [
      "import Markdown from 'react-markdown'",
      "import 'marked'",
      "export { default } from 'markdown-it'",
      "const raw = await import('rehype-raw')",
      'const m = require("showdown")',
      "import type { Options } from 'react-markdown/lib'",
    ].join('\n')
    expect(imported(text)).toEqual([
      'react-markdown',
      'marked',
      'markdown-it',
      'rehype-raw',
      'showdown',
      'react-markdown',
    ])
  })

  it('render Markdown only through MarkdownContent', () => {
    const offenders = sources.flatMap(({ file, text }) =>
      imported(text)
        .filter(pkg => RAW_HTML.has(pkg) || (RENDERERS.has(pkg) && file !== OWNER))
        .map(pkg => `${file}: ${pkg}`),
    )
    expect(offenders).toEqual([])
    expect(imported(sources.find(s => s.file === OWNER)?.text ?? '')).toContain('react-markdown')
  })

  it('do not inject Markdown as HTML', () => {
    const offenders = sources
      .filter(({ file }) => file !== OWNER)
      .filter(
        ({ text }) =>
          /markdown/i.test(text) && /dangerouslySetInnerHTML|\.(?:inner|outer)HTML\s*=|insertAdjacentHTML/.test(text),
      )
      .map(({ file }) => file)
    expect(offenders).toEqual([])
  })
})
