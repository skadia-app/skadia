// The terms of users' scheduled tasks are in every glossary, and the
// catalogues name the page and the admin views with them.
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from './i18n'
import { resources } from './resources'
import { getRunMessage, getSkipReasonText, getTaskLabel } from '@/lib/taskLabels'

type Tree = { [key: string]: string | Tree }

function value(tree: Tree, path: string): string | undefined {
  let node: string | Tree | undefined = tree
  for (const part of path.split('.')) {
    if (!node || typeof node === 'string') return undefined
    node = node[part]
  }
  return typeof node === 'string' ? node : undefined
}

/** Title of the Workshop page, users' tasks tab and database jobs section, as each glossary names them. */
const TERMS: Record<string, { page: string; userTasks: string; dbJobs: string }> = {
  de: { page: 'Geplante Aufgaben', userTasks: 'Nutzer-Aufgaben', dbJobs: 'Datenbank-Aufgaben' },
  en: { page: 'Scheduled tasks', userTasks: "Users' tasks", dbJobs: 'Database tasks' },
  fr: { page: 'Tâches planifiées', userTasks: 'Tâches des utilisateurs', dbJobs: 'Tâches de la base de données' },
  it: { page: 'Operazioni pianificate', userTasks: 'Attività degli utenti', dbJobs: 'Attività del database' },
  es: { page: 'Tareas programadas', userTasks: 'Tareas de los usuarios', dbJobs: 'Tareas de la base de datos' },
}

describe('scheduled task terms', () => {
  it.each(Object.keys(TERMS))('are in the %s glossary', lang => {
    const glossary = readFileSync(resolve(process.cwd(), `src/i18n/glossary.${lang}.md`), 'utf8').toLowerCase()
    for (const term of Object.values(TERMS[lang])) expect(glossary, `${lang}: ${term}`).toContain(term.toLowerCase())
  })

  it.each(Object.keys(TERMS))('name the page and the admin views in the %s catalogue', lang => {
    const catalog = resources[lang as keyof typeof resources] as unknown as Tree
    const terms = TERMS[lang]
    expect(value(catalog, 'workshopTasks.title')).toBe(terms.page)
    expect(value(catalog, 'workshopOperations.workshop.sections.tasksTitle')).toBe(terms.page)
    expect(value(catalog, 'tasks.userTasks.tab')).toBe(terms.userTasks)
    expect(value(catalog, 'tasks.dbJobs.title')).toBe(terms.dbJobs)
  })
})

describe('scheduled task texts', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('pluralize the limit errors by count and read plainly without one', async () => {
    expect(i18n.t('workshopTasks.errors.schedule_limit', { count: 10 })).toBe(
      'Du kannst höchstens 10 Aufgaben planen. Lösche eine, bevor du eine neue planst.',
    )
    expect(i18n.t('workshopTasks.errors.once_too_close', { count: 42 })).toContain('mindestens 42 Stunden Abstand')
    expect(i18n.t('workshopTasks.errors.interval_below_minimum', { count: 7 })).toContain('mindestens 7 Tage')
    expect(i18n.t('workshopTasks.errors.schedule_limit')).toBe(
      'Du hast die Höchstzahl geplanter Aufgaben erreicht. Lösche eine, bevor du eine neue planst.',
    )
    await i18n.changeLanguage('en')
    expect(i18n.t('workshopTasks.errors.interval_below_minimum', { count: 1 })).toContain('at least 1 day between')
  })

  it('resolve the task label, run messages and skip reasons of the recompute', () => {
    expect(getTaskLabel('activities.recompute')).toBe('Aktivitäten neu verarbeiten')
    expect(
      getRunMessage({
        message_code: 'workshopOperations.reprocess.run.done',
        params: { processed: 148, failed: 2, total: 150 },
      })?.text,
    ).toBe('Neu verarbeitet: 148 von 150. Fehlgeschlagen: 2.')
    expect(
      getRunMessage({
        message_code: 'workshopOperations.reprocess.run.tooManyFailures',
        params: { failed: 20, total: 150 },
      })?.text,
    ).toContain('(20 von 150)')
    expect(
      getRunMessage({
        message_code: 'workshopOperations.reprocess.run.scopeUnavailable',
        params: { feature: 'surface_enrichment', reason: 'disabled' },
      })?.text,
    ).not.toContain('surface_enrichment')
    expect(getSkipReasonText('no_matching_scope')).toContain('nutzt keine Kartendaten')
    expect(getSkipReasonText('no_matching_activities')).toContain('Keine Aktivität')
  })
})
