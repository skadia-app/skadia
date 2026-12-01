import { parse } from '@babel/parser'
import type { Node } from '@babel/types'

export interface HardcodedTextIssue {
  code: 'hardcoded-ui-text'
  file: string
  text: string
  location: 'jsx-text' | 'jsx-attribute' | 'call-argument' | 'object-property'
}

const UI_ATTRIBUTE_NAMES = new Set(['aria-label', 'title', 'placeholder', 'alt'])
const UI_CALL_NAMES = new Set(['alert', 'confirm', 'prompt', 'toast', 'notify', 'showToast', 'Notification'])
const UI_PROPERTY_NAMES = new Set([
  'actionLabel',
  'alt',
  'description',
  'emptyText',
  'errorText',
  'label',
  'loadingText',
  'message',
  'placeholder',
  'subtitle',
  'title',
  'tooltip',
])

const SKIPPED_AST_KEYS = new Set([
  'type',
  'loc',
  'start',
  'end',
  'extra',
  'leadingComments',
  'trailingComments',
  'innerComments',
  'comments',
  'tokens',
])

function normalizedText(text: string): string {
  return text.replace(/\s+/g, ' ').trim()
}

function isHumanText(text: string): boolean {
  const value = normalizedText(text)
  if (value.length < 2) return false
  if (value.startsWith('/api/') || value.startsWith('/')) return false
  if (/^(text|bg|border|rounded|font|flex|grid|items|justify|gap|p|m|w|h)-/.test(value)) return false
  if (/^[a-z][a-z0-9]*(?:[.-]+[A-Za-z0-9_{}]+)+$/.test(value)) return false
  return /[A-Za-zÄÖÜäöüßÀ-ÿ]/.test(value)
}

function literalText(node: Node | null | undefined): string | undefined {
  if (!node) return undefined
  if (node.type === 'StringLiteral') return node.value
  if (node.type === 'TemplateLiteral' && node.expressions.length === 0 && node.quasis.length === 1) {
    return node.quasis[0].value.cooked ?? node.quasis[0].value.raw
  }
  return undefined
}

function calleeNames(node: Node): string[] {
  if (node.type === 'Identifier') return [node.name]
  if (node.type === 'MemberExpression' && !node.computed && node.property.type === 'Identifier') {
    return [node.property.name, ...calleeNames(node.object)]
  }
  return []
}

function propertyName(node: Node): string | undefined {
  if (node.type === 'Identifier') return node.name
  if (node.type === 'StringLiteral') return node.value
  if (node.type === 'NumericLiteral') return String(node.value)
  return undefined
}

function isAstNode(value: unknown): value is Node {
  return typeof value === 'object' && value !== null && typeof (value as { type?: unknown }).type === 'string'
}

export function auditSourceText(file: string, source: string): HardcodedTextIssue[] {
  const ast = parse(source, {
    sourceType: 'unambiguous',
    plugins: ['typescript', 'jsx'],
  })
  const issues: HardcodedTextIssue[] = []

  function visit(node: Node) {
    if (node.type === 'JSXText') {
      const raw = typeof node.extra?.raw === 'string' ? node.extra.raw : node.value
      const text = normalizedText(raw)
      if (isHumanText(text)) {
        issues.push({ code: 'hardcoded-ui-text', file, text, location: 'jsx-text' })
      }
    }

    if (
      node.type === 'JSXAttribute' &&
      node.name.type === 'JSXIdentifier' &&
      UI_ATTRIBUTE_NAMES.has(node.name.name) &&
      node.value?.type === 'StringLiteral'
    ) {
      const text = normalizedText(node.value.value)
      if (isHumanText(text)) {
        issues.push({ code: 'hardcoded-ui-text', file, text, location: 'jsx-attribute' })
      }
    }

    if (node.type === 'CallExpression' && calleeNames(node.callee).some(name => UI_CALL_NAMES.has(name))) {
      const firstArg = node.arguments[0]
      const text = firstArg && isAstNode(firstArg) ? literalText(firstArg) : undefined
      if (text && isHumanText(text)) {
        issues.push({ code: 'hardcoded-ui-text', file, text: normalizedText(text), location: 'call-argument' })
      }
    }

    if (node.type === 'NewExpression' && node.callee.type === 'Identifier' && node.callee.name === 'Notification') {
      const firstArg = node.arguments[0]
      const text = firstArg && isAstNode(firstArg) ? literalText(firstArg) : undefined
      if (text && isHumanText(text)) {
        issues.push({ code: 'hardcoded-ui-text', file, text: normalizedText(text), location: 'call-argument' })
      }
    }

    if (node.type === 'ObjectProperty' && !node.computed && UI_PROPERTY_NAMES.has(propertyName(node.key) ?? '')) {
      const text = isAstNode(node.value) ? literalText(node.value) : undefined
      if (text && isHumanText(text)) {
        issues.push({ code: 'hardcoded-ui-text', file, text: normalizedText(text), location: 'object-property' })
      }
    }

    for (const [key, value] of Object.entries(node)) {
      if (SKIPPED_AST_KEYS.has(key) || !value) continue
      if (Array.isArray(value)) {
        for (const item of value) {
          if (isAstNode(item)) visit(item)
        }
      } else if (isAstNode(value)) {
        visit(value)
      }
    }
  }

  visit(ast.program)
  return issues
}
