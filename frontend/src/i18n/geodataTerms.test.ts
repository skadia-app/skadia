// The derived geodata terms are in every glossary, and the catalogues use
// one rendering per language for them.
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { resources } from './resources'

type Tree = { [key: string]: string | Tree }

function flatten(tree: Tree, prefix = ''): [string, string][] {
  return Object.entries(tree).flatMap(([k, v]) =>
    typeof v === 'string' ? [[`${prefix}${k}`, v] as [string, string]] : flatten(v, `${prefix}${k}.`),
  )
}

/** The rendering each glossary names for the four terms. */
const TERMS: Record<string, string[]> = {
  de: ['Zwischendateien', 'Landmarken', 'Routing-Segmente', 'veraltet'],
  en: ['intermediate files', 'landmarks', 'routing segments', 'outdated'],
  fr: ['fichiers intermédiaires', 'repères', 'segments de routage', 'obsolète'],
  it: ['file intermedi', 'punti di riferimento', 'segmenti di routing', 'obsoleto'],
  es: ['archivos intermedios', 'puntos de referencia', 'segmentos de enrutamiento', 'desactualizado'],
}

/** Renderings the glossaries rule out in the geodata, job and task texts. */
const RULED_OUT: Record<string, RegExp> = {
  fr: /points? de repère|landmark/i,
  it: /landmark/i,
  es: /landmark|obsolet/i,
}

describe('derived geodata terms', () => {
  it.each(Object.keys(TERMS))('are in the %s glossary', lang => {
    const glossary = readFileSync(resolve(process.cwd(), `src/i18n/glossary.${lang}.md`), 'utf8')
    for (const term of TERMS[lang]) expect(glossary, `${lang}: ${term}`).toContain(term)
  })

  it.each(Object.keys(RULED_OUT))('have one rendering in the %s catalogue', lang => {
    const catalog = resources[lang as keyof typeof resources] as unknown as Tree
    const hits = flatten(catalog).filter(
      ([key, value]) =>
        /^(geodata|jobs|tasks)\./.test(key) &&
        // The import category of map landmarks and the routing tokens stay as they are.
        key !== 'geodata.categories.landmarks' &&
        RULED_OUT[lang].test(value.replace(/routing_landmarks\w*/g, '')),
    )
    expect(hits).toEqual([])
  })
})
