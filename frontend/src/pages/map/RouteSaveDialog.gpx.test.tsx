import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { buildGpxRoute } from '@/hooks/routePlanner/gpxRoute'
import { i18n } from '@/i18n/i18n'
import { parseGpx } from '@/lib/gpx/parse'
import { previewFile } from '@/test/gpxPreview'
import { openSaveDialog, renderPlanner } from './planner.test-support'

afterEach(() => vi.unstubAllGlobals())

it('keeps an unavailable tag in the exact retry and lets the user remove it after rejection', async () => {
  const { page, server, planner } = await renderPlanner()
  const file = previewFile('<rte><rtept lat="0" lon="1"/><rtept lat="0" lon="2"/></rte>')
  const data = await parseGpx(file)
  if ('error' in data) throw new Error(data.error)
  const built = buildGpxRoute(data.preview.lines[0], { name: 'Test', sport_type: 'hiking' })
  if ('error' in built) throw new Error(built.error)
  await act(async () => {
    page().requestGpxDraft(built.draft)
  })
  await openSaveDialog()
  const dialog = within(screen.getByRole('dialog'))
  fireEvent.focus(dialog.getByPlaceholderText(i18n.t('routePlanner.metadata.searchTagPlaceholder')))
  fireEvent.click(await dialog.findByRole('button', { name: 'Alpen' }))
  const save = () => fireEvent.click(dialog.getByRole('button', { name: i18n.t('routePlanner.save.save') }))
  const sent = () => server.sent('POST', '/routes/gpx').map(request => request.body)
  server.answerOnce('POST', '/routes/gpx', () => ({ status: 502, body: {} }))
  save()
  await dialog.findByText(i18n.t('gpx.save.uncertain'))
  server.answerOnce('GET', '/tags', () => ({ body: [] }))
  server.answerOnce('POST', '/routes/gpx', () => ({ status: 400, body: {} }))
  fireEvent.click(dialog.getByRole('button', { name: i18n.t('common.retry') }))
  await dialog.findByText(i18n.t('gpx.save.failed'))
  expect(sent()[0].tag_ids).toEqual(['11111111-1111-4111-8111-111111111111'])
  expect(sent()[1]).toEqual(sent()[0])
  const name = i18n.t('activityOperations.filters.unknownTag')
  fireEvent.click(await dialog.findByRole('button', { name: i18n.t('routePlanner.metadata.removeTag', { name }) }))
  save()
  await waitFor(() => expect(planner().editingRouteId).toBe('gpx-route-1'))
  expect(sent()[2]).not.toHaveProperty('tag_ids')
  expect(sent()[2].operation_id).not.toBe(sent()[1].operation_id)
  expect(server.sent('PUT')).toHaveLength(0)
})
