import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { PersonalCatalog } from '@/lib/gearSchema'
import { ownType } from '../editor/OwnType'
import { useCatalogAddition } from './useCatalogAddition'

const { server, addToast } = vi.hoisted(() => ({
  server: { revision: 'r1', personal: {} as object, fails: false },
  addToast: vi.fn(),
}))
vi.mock('@/lib/auth', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/auth')>()),
  isAuthenticated: () => false,
  apiFetch: async () =>
    server.fails
      ? new Response('{}', { status: 503 })
      : Response.json({ gearTypes: [], attributes: [], personal: server.personal }),
}))
vi.mock('@/api/workshop', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/workshop')>()),
  useWorkshopRevision: () => async () => server.revision,
}))
vi.mock('@/lib/toast', () => ({ useOptionalToast: () => ({ addToast }) }))

it('adds each type to the saved catalog and starts from the revision the last save left', async () => {
  const start = vi.fn()
  const { result } = renderHook(() => useCatalogAddition(start), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        {children}
      </QueryClientProvider>
    ),
  })
  const add = (name: string) =>
    act(async () => result.current(ownType({ name, fields: [] }, 'en').add, () => {}) as unknown as Promise<void>)
  const sent = () => {
    const [changes, , revision] = start.mock.lastCall ?? []
    const catalog = changes[0].data.catalog as PersonalCatalog
    return { catalog, revision, names: catalog.componentTypes?.map(type => type.labelDe) }
  }
  await add('Hitch')
  expect(sent()).toMatchObject({ revision: 'r1', names: ['Hitch'] })
  server.personal = sent().catalog
  server.revision = 'r2'
  // The page around the editor has not been read again.
  await add('Trailer')
  expect(sent()).toMatchObject({ revision: 'r2', names: ['Hitch', 'Trailer'] })

  server.fails = true
  await add('Flag')
  expect(start).toHaveBeenCalledTimes(2)
  expect(addToast).toHaveBeenCalledOnce()
})
