import { afterEach, expect, it, vi } from 'vitest'
import { createLocationTag, fetchTagActivities } from './tags'

afterEach(() => vi.restoreAllMocks())

it('takes the activity itself as tagged if the server does not name the recordings', async () => {
  vi.spyOn(globalThis, 'fetch').mockResolvedValue(
    new Response(JSON.stringify([{ id: 'old' }, { id: 'new', tagged_activity_ids: ['part-1', 'part-2'] }])),
  )
  const activities = await fetchTagActivities('tag')
  expect(activities.map(activity => activity.tagged_activity_ids)).toEqual([['old'], ['part-1', 'part-2']])
})

it('creates just a pin with both zero coordinates and a contrasting foreground', async () => {
  const request = vi
    .spyOn(globalThis, 'fetch')
    .mockResolvedValue(new Response(JSON.stringify({ id: 'pin', name: 'Origin', lat: 0, lng: 0 }), { status: 201 }))
  const tag = await createLocationTag({ name: '  Origin  ', color: '#FFFFFF', lat: 0, lng: 0 })
  expect(tag.id).toBe('pin')
  expect(request).toHaveBeenCalledOnce()
  const [[url, options]] = request.mock.calls
  expect(String(url)).toMatch(/\/tags$/)
  expect(options?.method).toBe('POST')
  expect(JSON.parse(String(options?.body))).toEqual({
    name: 'Origin',
    color: '#FFFFFF',
    text_color: '#000000',
    lat: 0,
    lng: 0,
  })
})
