import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import App from '@/App'
import { AboutSkadia } from '@/components/AboutSkadia'
import { legalBuild, PROJECT_URL } from '@/lib/legalBuild'
import { publicSource } from '@/lib/publicSource'

const jsonPath = `/assets/legal/${'a'.repeat(64)}/third-party-notices.json`
const textPath = `/assets/legal/${'b'.repeat(64)}/third-party-notices.txt`
const licensePath = `/assets/legal/${'c'.repeat(64)}/skadia-license.txt`
const hash = '1'.repeat(64)
const text = '<img src="https://example.org/image"> <script>alert(1)</script>'
const component = {
  id: 'one',
  name: 'Example',
  version: '1.0',
  license: 'MIT',
  kind: 'package',
  carriers: [],
  texts: [{ label: 'LICENSE', role: 'license', hash }],
}
const notices = {
  schemaVersion: 1,
  components: [
    component,
    {
      ...component,
      id: 'two',
      name: 'Another',
      kind: 'embedded',
      version: null,
      carriers: ['one'],
      source: 'javascript:alert(1)',
      license: 'BSD-2-Clause',
    },
  ],
  texts: { [hash]: text },
}

function metadata(entries: Record<string, string>) {
  for (const [key, content] of Object.entries(entries)) {
    const meta = document.createElement('meta')
    meta.name = `skadia-${key}`
    meta.content = content
    document.head.append(meta)
  }
}

function buildFiles() {
  metadata({ 'notices-json': jsonPath, 'notices-text': textPath, 'license-text': licensePath })
}

afterEach(() => {
  for (const tag of document.querySelectorAll('meta[name^="skadia-"]')) tag.remove()
  vi.restoreAllMocks()
})

describe('web licenses', () => {
  it.each(['/licenses', '/licenses/'])('opens %s and changes language without a session or API access', async path => {
    const requests = vi.spyOn(globalThis, 'fetch').mockRejectedValue(new Error('Unexpected request'))
    const source = 'https://code.example.org/fork/tree/v1'
    metadata({ 'source-url': source, release: 'v1' })
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter initialEntries={[path]}>
          <App />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByRole('heading', { name: 'Über Skadia' })).toBeVisible()
    expect(screen.queryByText(/^Web-Version /)).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Quellcode dieser Version' })).toHaveAttribute('href', source)
    await userEvent.click(screen.getByRole('button', { name: 'English' }))
    expect(await screen.findByText('About Skadia')).toBeVisible()
    expect(screen.getByText(/production build/)).toBeVisible()
    expect(requests).not.toHaveBeenCalled()
  })

  it('loads pinned notices only on demand and searches and expands locally without executing markup', async () => {
    buildFiles()
    const requests = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(Response.json(notices))
    render(<AboutSkadia />)
    const user = userEvent.setup()
    expect(screen.getByRole('link', { name: 'Lizenztext lesen' })).toHaveAttribute('href', licensePath)
    expect(screen.getByRole('link', { name: 'Text herunterladen' })).toHaveAttribute('download')
    expect(requests).not.toHaveBeenCalled()

    await user.click(screen.getByRole('button', { name: 'Hinweise anzeigen' }))
    const search = await screen.findByRole('searchbox')
    expect(requests).toHaveBeenCalledWith(
      jsonPath,
      expect.objectContaining({ mode: 'same-origin', credentials: 'omit' }),
    )
    expect(screen.getByRole('status')).toHaveTextContent('2 Treffer')
    await user.type(search, 'bSd')
    expect(screen.getByRole('status')).toHaveTextContent('1 Treffer')
    await user.tab()
    expect(screen.getByRole('button', { name: /Another/ })).toHaveFocus()
    await user.keyboard('{Enter}')
    expect(screen.getByText('Verwendet in Example 1.0')).toBeVisible()
    expect(screen.getByText(text).tagName).toBe('PRE')
    expect(screen.queryByRole('img')).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Herkunft' })).not.toBeInTheDocument()
    await user.type(search, 'missing')
    await user.click(screen.getByRole('button', { name: 'Suche zurücksetzen' }))
    expect(search).toHaveFocus()
    expect(screen.getByRole('status')).toHaveTextContent('2 Treffer')
    await user.type(search, 'EXAmple')
    expect(screen.getByRole('status')).toHaveTextContent('1 Treffer')
    expect(requests).toHaveBeenCalledTimes(1)
  })

  it.each([
    ['missing file', () => new Response(null, { status: 404 })],
    ['SPA fallback', () => new Response('<html></html>', { headers: { 'content-type': 'text/html' } })],
    ['invalid JSON', () => new Response('<html></html>', { headers: { 'content-type': 'application/json' } })],
    ['unknown schema', () => Response.json({ ...notices, schemaVersion: 2 })],
    ['missing text', () => Response.json({ ...notices, texts: {} })],
  ] as const)('retains the text download and retries the same file after %s', async (_, invalid) => {
    buildFiles()
    const requests = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(invalid())
      .mockResolvedValueOnce(Response.json(notices))
    render(<AboutSkadia />)
    await userEvent.click(screen.getByRole('button', { name: 'Hinweise anzeigen' }))
    expect(await screen.findByRole('alert')).toBeVisible()
    expect(screen.getByRole('link', { name: 'Text herunterladen' })).toHaveAttribute('href', textPath)
    await userEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByRole('searchbox')).toBeVisible()
    expect(requests.mock.calls.map(([url]) => url)).toEqual([jsonPath, jsonPath])
  })

  it('uses the upstream revision for the changelog only with matching release sources', () => {
    const commit = 'a'.repeat(40)
    metadata({ commit })
    expect(legalBuild().version).toBe(commit.slice(0, 12))
    expect(legalBuild().changes).toContain('/main/')
    metadata({ 'source-url': `${PROJECT_URL}/tree/${commit}`, release: 'v1' })
    expect(legalBuild().version).toBe('v1')
    expect(legalBuild().changes).toContain(`/${commit}/`)
    document.querySelector<HTMLMetaElement>('meta[name="skadia-source-url"]')!.content =
      'https://code.example.org/fork/tree/v1'
    expect(legalBuild().changes).toContain('/main/')
  })

  it('rejects local hosts, credentials, query strings, fragments and unsafe schemes', () => {
    for (const source of [
      'https://localhost',
      'https://app.local.',
      'https://source.internal',
      'https://127.0.0.1',
      'https://0x7f000001',
      'https://[::1]',
      'https://@example.org',
      'https://user:pass@example.org',
      'https://example.org?',
      'https://example.org#revision',
      'http://example.org',
      'javascript:alert(1)',
    ])
      expect(publicSource(source), source).toBeUndefined()
  })
})
