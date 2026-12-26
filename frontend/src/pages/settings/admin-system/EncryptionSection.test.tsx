import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { EncryptionUsage } from '@/api/encryption'
import { EncryptionSection } from './EncryptionSection'

const fetchEncryptionUsage = vi.hoisted(() => vi.fn())
vi.mock('@/api/encryption', () => ({ fetchEncryptionUsage }))

function respond(usage: Partial<EncryptionUsage>) {
  fetchEncryptionUsage.mockResolvedValue({
    can_store: true,
    keys: [{ variables: [{ name: 'ENCRYPTION_KEY' }], current: true, values: 3 }],
    outdated: 0,
    settled: true,
    failing: false,
    unusable: [],
    ...usage,
  })
}

function show(usage: Partial<EncryptionUsage>) {
  respond(usage)
  renderSection()
}

function renderSection() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <EncryptionSection />
    </QueryClientProvider>,
  )
}

const earlier = (values: number, position = 1) => ({
  variables: [{ name: 'ENCRYPTION_KEY_PREVIOUS', position }],
  current: false,
  values,
})

describe('EncryptionSection', () => {
  beforeEach(() => vi.clearAllMocks())

  it('says in one sentence that everything is stored with the current key', async () => {
    show({})
    await screen.findByText(/mit dem aktuellen Schlüssel gespeichert/)
    expect(screen.queryByText(/Derselbe Schlüssel/)).not.toBeInTheDocument()
    expect(screen.queryByRole('list')).not.toBeInTheDocument()
  })

  it.each([
    [{ outdated: 2, settled: false }, /stellt 2 Werte innerhalb der nächsten zehn Minuten .* um/],
    [{ outdated: 2, settled: false, failing: true }, /2 Werte konnten noch nicht .* Server-Log/],
    [{ outdated: 2, settled: true, failing: true }, /2 Werte konnten nicht .* Server-Log\. .* starte Skadia neu/],
    [{ outdated: 1, settled: true }, /1 Wert ist noch nicht .* Starte Skadia neu/],
    [{ can_store: false, keys: [] }, /Setze ENCRYPTION_KEY/],
  ])('describes the state %j', async (usage, text) => {
    show(usage)
    expect(await screen.findByText(text)).toBeInTheDocument()
  })

  it('releases a key only when no value needs it and the server has finished', async () => {
    show({
      keys: [earlier(2), earlier(0, 2), earlier(0, 3)],
    })
    const items = await screen.findAllByRole('listitem')
    expect(items.map(item => item.textContent)).toEqual([
      expect.stringMatching(/ENCRYPTION_KEY_PREVIOUS \(Nr\. 1\).*2 Werte brauchen/),
      expect.stringMatching(
        /ENCRYPTION_KEY_PREVIOUS \(Nr\. 2\)ENCRYPTION_KEY_PREVIOUS \(Nr\. 3\).*kannst du sie entfernen/,
      ),
    ])
  })

  it('keeps an unused key until the second run', async () => {
    show({ keys: [earlier(0)], settled: false })
    expect(await screen.findByRole('listitem')).toHaveTextContent(/Lass ihn noch stehen/)
  })

  it('names the reasons and the place to enter unusable values again', async () => {
    show({
      unusable: [
        { store: 'komoot_credentials', no_key: 2, misplaced: 1, no_address: 0 },
        { store: 'llm_system_config', no_key: 0, misplaced: 0, no_address: 1 },
      ],
    })
    const [komoot, models] = await screen.findAllByRole('listitem')
    expect(komoot).toHaveTextContent(
      /Komoot.*2 Werte brauchen einen fehlenden Schlüssel.*älteres Format.*1 Wert gehört an eine andere Stelle.*neu bei Komoot anmelden/,
    )
    expect(models).toHaveTextContent(/fehlt die Adresse.*KI & ML/)
    expect(models).not.toHaveTextContent(/0 Werte/)
    expect(
      screen.getByText(
        /Sicherung.*separat.*Zwischenversion.*d80cdfd79c.*trage ihn in ENCRYPTION_KEY_PREVIOUS ein .* Falls beides/,
      ),
    ).toBeInTheDocument()
  })

  it('does not ask for values again that cannot be stored', async () => {
    show({
      can_store: false,
      keys: [],
      unusable: [{ store: 'komoot_credentials', no_key: 1, misplaced: 0, no_address: 0 }],
    })
    expect(await screen.findByRole('listitem')).not.toHaveTextContent(/anmelden/)
    expect(screen.getByText(/trage ihn in ENCRYPTION_KEY ein/)).not.toHaveTextContent(/Falls beides/)
  })

  it('identifies only the repeated entry in the list of previous keys', async () => {
    show({
      keys: [
        { variables: [{ name: 'ENCRYPTION_KEY' }, ...earlier(0, 2).variables], current: true, values: 3 },
        earlier(1),
      ],
      outdated: 1,
    })
    await screen.findByText(/Derselbe Schlüssel/)
    expect(screen.getByRole('listitem')).toHaveTextContent(/Nr\. 1.*1 Wert braucht/)
  })

  it('does not ask to enter mails again', async () => {
    show({ unusable: [{ store: 'email_outbox', no_key: 1, misplaced: 0, no_address: 0 }] })
    expect(await screen.findByRole('listitem')).toHaveTextContent(/verfallen/)
    expect(screen.queryByText(/Falls beides/)).not.toBeInTheDocument()
  })

  it('loads again until the server has finished, and shows no earlier numbers after an error', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      const next = () => act(() => vi.advanceTimersByTimeAsync(30_000))
      show({ keys: [earlier(0)], settled: false })
      await screen.findByText(/Lass ihn noch stehen/)
      fetchEncryptionUsage.mockRejectedValueOnce(new Error('failed'))
      await next()
      expect(screen.getByRole('alert')).toBeInTheDocument()
      expect(screen.queryByRole('listitem')).not.toBeInTheDocument()
      respond({ keys: [earlier(0)] })
      await next()
      expect(screen.getByRole('listitem')).toHaveTextContent(/kannst du ihn entfernen/)
      const loaded = fetchEncryptionUsage.mock.calls.length
      await next()
      await next()
      expect(fetchEncryptionUsage).toHaveBeenCalledTimes(loaded)
    } finally {
      vi.useRealTimers()
    }
  })

  it('offers to load again after an error', async () => {
    fetchEncryptionUsage.mockRejectedValueOnce(new Error('failed'))
    renderSection()
    expect(await screen.findByRole('alert')).toHaveTextContent(/konnte nicht geladen werden/)
    respond({})
    await userEvent.click(screen.getByRole('button'))
    await screen.findByText(/mit dem aktuellen Schlüssel gespeichert/)
  })
})
