import { QueryClient } from '@tanstack/react-query'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, sep } from 'node:path'
import { describe, expect, it, vi } from 'vitest'

import { invalidateAfterCountingChange } from './countingInvalidation'
import {
  ACTIVITY_LIST_QUERY_KEYS,
  CROSS_ACTIVITY_QUERY_KEYS,
  invalidateAfterDerivedRecompute,
  invalidateAfterEditApply,
  invalidateAfterSplit,
  invalidateAfterValueDecision,
  invalidateAfterValueRun,
} from './valueCheckInvalidation'
import { VALUE_CHECK_ROOT, VALUE_CHECK_STATUS_ROOT, VALUE_REVIEW_OPEN_PARTS_KEY } from './valueCheckQueryKeys'

// Source-scan guard: every query-key root in the source must be classified as
// either refreshed after a value change (a decision, a re-check or a bulk run
// changed the distance, elevation or moving time of activities) or unaffected,
// with the reason. A new reader of activity totals or of values derived from
// them then fails this test until it is added to the invalidation sets in
// `valueCheckInvalidation.ts` or classified as unaffected.
//
// Scanned: `queryKey: ['root', …]` literals and key constants/builders named
// `…_KEY`, `…QueryKey` or `queryKey` that start with a literal root, and keys
// that spread a prefix array declared in the same file
// (`const queryPrefix = ['root', …]` … `queryKey: [...queryPrefix, 'part']`).

const SRC = join(__dirname, '..')

function sourceFiles(dir: string): string[] {
  const out: string[] = []
  for (const name of readdirSync(dir)) {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) {
      out.push(...sourceFiles(path))
    } else if (/\.(ts|tsx)$/.test(name) && !/\.test\.(ts|tsx)$/.test(name) && !name.endsWith('.d.ts')) {
      out.push(path)
    }
  }
  return out
}

const KEY_LITERAL = /queryKey\s*:\s*\[\s*['"`]([^'"`$]+)['"`]/g
const KEY_CONSTANT =
  /(?:_KEY|QueryKey|QUERY_KEY|\bqueryKey)\s*(?::[^=\n]+)?=\s*(?:useMemo\(\s*\(\)\s*=>\s*)?(?:\([^)]*\)\s*=>\s*)?\[\s*['"`]([^'"`$]+)['"`]/g

const PREFIX_DECLARATION = /\b(?:const|let)\s+(\w+)\s*(?::[^=\n]+)?=\s*\[\s*['"`]([^'"`$]+)['"`]/g
const KEY_SPREAD = /queryKey\s*:\s*\[\s*\.\.\.\s*(\w+)/g

/** Query-key roots found in the given source texts. */
function scanQueryKeyRoots(texts: readonly string[]): Set<string> {
  const roots = new Set<string>()
  for (const text of texts) {
    for (const re of [KEY_LITERAL, KEY_CONSTANT]) {
      for (const m of text.matchAll(re)) roots.add(m[1])
    }
    const prefixes = new Map<string, string>()
    for (const m of text.matchAll(PREFIX_DECLARATION)) prefixes.set(m[1], m[2])
    for (const m of text.matchAll(KEY_SPREAD)) {
      const root = prefixes.get(m[1])
      if (root) roots.add(root)
    }
  }
  return roots
}

const sourceTexts = sourceFiles(SRC).map(path => ({
  rel: relative(SRC, path).split(sep).join('/'),
  text: readFileSync(path, 'utf8'),
}))

// The value-check roots are string constants imported from their module.
const roots = scanQueryKeyRoots(sourceTexts.map(f => f.text))
for (const root of [VALUE_CHECK_ROOT, VALUE_CHECK_STATUS_ROOT, VALUE_REVIEW_OPEN_PARTS_KEY]) roots.add(root)

/**
 * Refreshed by `invalidateAfterValueRun` (account-wide, by root: mounted
 * queries refetch, cached ones of other activities are marked stale).
 */
const ACCOUNT_WIDE = [
  'activity',
  'activity-children',
  VALUE_CHECK_ROOT,
  VALUE_CHECK_STATUS_ROOT,
  VALUE_REVIEW_OPEN_PARTS_KEY,
  // readers of one activity that apply or derive from the effective values
  'activity-streams',
  'activity-laps',
  'activity-splits',
  'activity-climbpro',
  'zone-distribution',
  'activity-track-summary',
  'geo-tags',
  'activity-geo-tags',
  'multisport-streams',
  'recording-group',
  'activity-best-efforts',
  'activity-segments',
  'activity-climbs',
  'activity-stops',
  'activity-intervals',
  'detected-laps',
  // activity lists that show the totals
  'activities',
  'activities-infinite',
  'calendar-activities',
  'activities-year',
  'device-activities',
  'fusion-queue',
  'recording-group-members',
  'summit-activities',
  'tag-activities',
  'workout',
  // cross-activity aggregates computed from the effective values
  'analytics',
  'calendar-pmc',
  'distributions',
  'eddington',
  'gear',
  'gear-costs',
  'gear-detail',
  'lifetime-stats',
  'maintenance-alerts',
  'workshop',
  'personal-records',
  'pr-history',
  'rule-preview',
  'segment-leaderboard',
  'segment-versions',
  'segment-performances',
  'segment-prs',
  'segment-prs-global-top',
  'sport-type-stats',
  'streaks',
  'yearly-overview',
]

/**
 * Refreshed for the one activity (`[root, id]`) by a decision, an edit, a split
 * or the derived recompute. Not refreshed by a value run: the track is geometry,
 * which only a trim changes.
 */
const PER_ACTIVITY = ['activity-track']

/**
 * Roots that no value change touches, but that count activities: refreshed when
 * an activity is excluded, deleted or grouped (`countingInvalidation.ts`).
 */
const COUNTS_ACTIVITIES: Record<string, string[]> = {
  'statistics and records computed from recorded streams': [
    'power-curve',
    'running-form',
    'running-form-baseline',
    'best-effort-exclusions',
  ],
  'places reached: tiles, points of interest and summits': [
    'terra-incognita',
    'visited-pois',
    'summit-collection',
    'summit-collection-all',
    'summit-tile-version',
  ],
  'recording groups and the badge of open ones': ['recording-groups', 'recording-groups-badge'],
  'number of activities of a tag, device or workout': [
    'tags',
    'tag-delete-impact',
    'tag-merge-preview',
    'device',
    'devices',
    'devices-all',
    'devices-recorders',
    'workouts',
  ],
  'number of efforts of a segment': ['segment', 'segments', 'segments-overlay-list', 'map-segments'],
  'usage and assignments of gear': ['gear-list', 'chain-rotation', 'component-service-intervals', 'service-intervals'],
  'areas suggested from recorded activities': ['geodata-suggestions'],
  'lists of activities that show date, sport and title only': [
    'activities-search',
    'activities-for-reprocess',
    'unlocated-activities',
  ],
  'photos of activities': ['map-photos', 'photo-feed', 'photo-search'],
}

/** Roots that neither a value change nor a change of what counts touches, grouped by the reason. */
const UNAFFECTED: Record<string, string[]> = {
  'counts trips by what others may see, read anew each time the view opens': ['shared-map-summary'],
  'background job and notification state': [
    'active-jobs',
    'notifications',
    'value-job',
    'value-review-bulk-job',
    'activity-value-check-expect',
    'activity-value-check-poll',
    'import-queue',
    'import-queue-count',
    'import-queue-ignored-photos',
    'imports',
    'data-export-latest',
  ],
  'editor draft of one activity; the editor refetches it itself': ['activity-edits'],
  'recorded sets, lengths, jumps, events, photos and sensors, which are not governed values': [
    'activity-sets',
    'activity-lengths',
    'activity-jumps',
    'activity-events',
    'activity-photos',
    'activity-sensors',
    'developer-fields',
    'dive-info',
  ],
  'derived from the stored stream by detection, not from the governed values': ['lift-candidates'],
  'enrichment state and geo data of an activity, independent of the totals': [
    'enrichment-status',
    'enrichment-settings',
    'geocoding-gap',
    'dem-region-status',
    'coverage-info',
  ],
  'device wellness data imported from a device, not computed from activities': ['health'],
  'gear lists, components and documents that show names, status and service state only': [
    'gear-documents',
    'gear-document-image',
    'gear-duplicate-candidates',
    'gear-distinct-pairs',
    'gear-for-transfer',
    'pending-review-gear',
    'bike-setups',
    'component-documents',
    'component-history',
    'component-presets',
    'component-services',
    'service-events',
  ],
  'the merge preview, read anew by every dialog and confirmed by its digest': ['gear-merge-preview'],
  'the connection to a Garmin account and its list, which hold no value of an activity': [
    'garmin-connection',
    'garmin-comparison',
  ],
  'gear catalog definitions and defaults': ['gear-schema'],
  'sensors and value rules of devices': ['devices-sensors', 'device-value-rules'],
  'segment, route and map objects whose geometry and metadata do not depend on the activity values': [
    'segment-favorite',
    'segment-lap-preview',
    'route',
    'routes',
    'routing-profiles',
    'custom-maps',
    'custom-map-markers',
    'all-custom-map-markers',
    'geo-notices',
    'map-layers',
    'user-map-layers',
    'imagery-index',
    'map-overlay-style',
    'map-overlay-service',
    'map-current-image',
    'map-time-check',
    'elevation-relief',
    'area-map',
    'system-layer-keys',
    'heatmap-settings',
    'privacy-zones',
  ],
  'target objects (places, regions, collections) and their overlays': [
    'target-collection',
    'target-collections',
    'target-member-collections',
    'target-member-places',
    'target-member-privacy-zones',
    'target-member-publications',
    'target-member-regions',
    'target-member-segments',
    'target-member-tags',
    'target-object',
    'target-overlays',
    'target-places',
    'target-regions',
  ],
  'tags, rules and file schemas': [
    'automation-rules',
    'rule-editor-segments',
    'rename-preview',
    'file-schemas',
    'file-schemas-context',
    'lift-detection-config',
  ],
  'account, settings, admin and capability reads': [
    'user',
    'user-profile',
    'sport-colors',
    'me',
    'authConfig',
    'auth-image',
    'capabilities',
    'agent-access',
    'agent-rights-catalog',
    'chat-write-trust',
    'llm-config',
    'user-llm-options',
    'weatherSettings',
    'settings-limits',
    'training-zones',
    'import-settings',
    'library-dir',
    'hotfolder-settings',
    'my-api-keys',
    'my-sessions',
    'object-access-scopes',
    'audit-log',
    'ml-status',
    'ml-user-settings',
    'osm-status',
    'admin-email-templates',
    'admin-library-settings',
    'admin-map-layers',
    'admin-encryption',
    'admin-settings',
    'admin-speech',
    'speech',
    'admin-storage-dashboard',
    'admin-system-status',
    'admin-user-api-keys',
    'admin-user-library-dir',
    'admin-user-sessions',
    'admin-users',
    'admin-write-trust-limit',
  ],
  'scheduled jobs, their runs and the server instances that run them': [
    'admin-tasks',
    'admin-task-db-jobs',
    'admin-task-runs',
    'admin-task-schedules',
    'admin-task-settings',
    'admin-task-workers',
    'admin-user-task-schedules',
    'recompute-status',
    'user-tasks',
    'user-task-runs',
    'user-task-schedules',
  ],
  'geodata areas, area requests and the data the server holds, independent of activities': [
    'geodata-admin-requests',
    'geodata-areas',
    'geodata-available-areas',
    'geodata-catalog',
    'geodata-defaults',
    'geodata-plan',
    'geodata-requests',
    'geodata-storage',
    'geodata-user-catalog',
  ],
}

const unaffected = new Map<string, string>()
for (const [reason, keys] of [...Object.entries(UNAFFECTED), ...Object.entries(COUNTS_ACTIVITIES)]) {
  for (const key of keys) unaffected.set(key, reason)
}

function recordedRoots(run: (qc: QueryClient) => void): Set<string> {
  const qc = new QueryClient()
  const spy = vi.spyOn(qc, 'invalidateQueries')
  run(qc)
  return new Set(spy.mock.calls.map(c => (c[0] as { queryKey: unknown[] }).queryKey[0] as string))
}

describe('query keys vs. value invalidation guard', () => {
  it('finds the source tree', () => {
    expect(sourceTexts.some(f => f.rel === 'lib/valueCheckInvalidation.ts')).toBe(true)
    expect(roots.size).toBeGreaterThan(150)
    expect(roots.has('activity')).toBe(true)
    expect(roots.has('gear-detail')).toBe(true)
  })

  it('classifies every query-key root', () => {
    const classified = new Set<string>([...ACCOUNT_WIDE, ...PER_ACTIVITY, ...unaffected.keys()])
    const unclassified = [...roots].filter(root => !classified.has(root)).sort()
    expect(
      unclassified,
      'add the root to the invalidation sets in valueCheckInvalidation.ts and to ACCOUNT_WIDE/PER_ACTIVITY here, or to COUNTS_ACTIVITIES or UNAFFECTED with the reason',
    ).toEqual([])
  })

  it('lists no classified root that the source no longer uses', () => {
    const classified = [...ACCOUNT_WIDE, ...PER_ACTIVITY, ...unaffected.keys()]
    expect(classified.filter(root => !roots.has(root)).sort()).toEqual([])
  })

  it('classifies no root twice', () => {
    const all = [...ACCOUNT_WIDE, ...PER_ACTIVITY, ...unaffected.keys()]
    const duplicates = all.filter((root, i) => all.indexOf(root) !== i)
    expect(duplicates).toEqual([])
    expect(
      [UNAFFECTED, COUNTS_ACTIVITIES].flatMap(g => Object.values(g).flat()).length,
      'a root listed under two reasons',
    ).toBe(unaffected.size)
  })

  it('refreshes every account-wide root after a value run', () => {
    const invalidated = recordedRoots(qc => invalidateAfterValueRun(qc))
    expect(ACCOUNT_WIDE.filter(root => !invalidated.has(root)).sort()).toEqual([])
  })

  it('refreshes every root that counts activities after a change of what counts', () => {
    const invalidated = recordedRoots(qc => invalidateAfterCountingChange(qc))
    const counted = [
      ...Object.values(COUNTS_ACTIVITIES).flat(),
      ...ACTIVITY_LIST_QUERY_KEYS,
      ...CROSS_ACTIVITY_QUERY_KEYS,
      // Details of legs and secondary recordings reflect inherited exclusions.
      'activity',
      // ranks among all activities, and the members of a group
      'activity-best-efforts',
      'activity-segments',
      'recording-group',
    ]
    expect([...invalidated].sort()).toEqual([...new Set(counted)].sort())
  })

  it('refreshes every per-activity root after a decision, an edit, a split or the derived recompute', () => {
    const ctx = { groupId: 'g', memberIds: ['a', 'm'], parentId: 'p' }
    const invalidated = new Set<string>()
    for (const run of [
      (qc: QueryClient) => invalidateAfterValueDecision(qc, 'a', ctx),
      (qc: QueryClient) => invalidateAfterEditApply(qc, 'a', ctx),
      (qc: QueryClient) => invalidateAfterSplit(qc, 'a', 'b', ctx),
      (qc: QueryClient) => invalidateAfterDerivedRecompute(qc, 'a'),
    ]) {
      for (const root of recordedRoots(run)) invalidated.add(root)
    }
    expect(PER_ACTIVITY.filter(root => !invalidated.has(root)).sort()).toEqual([])
  })

  it('does not invalidate a root classified as unaffected', () => {
    const ctx = { groupId: 'g', memberIds: ['a', 'm'], parentId: 'p' }
    const invalidated = new Set<string>()
    for (const run of [
      (qc: QueryClient) => invalidateAfterValueRun(qc),
      (qc: QueryClient) => invalidateAfterSplit(qc, 'a', 'b', ctx),
      (qc: QueryClient) => invalidateAfterEditApply(qc, 'a', ctx),
    ]) {
      for (const root of recordedRoots(run)) invalidated.add(root)
    }
    const contradictions = [...unaffected.keys()].filter(root => invalidated.has(root)).sort()
    expect(contradictions).toEqual([])
  })

  it('detects key literals, constants and builders', () => {
    const found = scanQueryKeyRoots([
      "useQuery({ queryKey: ['literal-root', id] })",
      "useQuery({\n  queryKey: [\n    'multi-line-root',\n    id,\n  ] })",
      "const SOME_KEY = ['constant-root', 'x'] as const",
      "const pollQueryKey = (id: string) => ['builder-root', id] as const",
      "const queryKey = useMemo(() => ['memo-root', userId], [userId])",
      "const MODIFIER_KEYS = ['not-a-query-key']",
      "const label = ['plain-array']",
      "const queryPrefix = ['spread-root', kind, id]\nuseQuery({ queryKey: [...queryPrefix, 'part'] })",
      "const unusedPrefix = ['unused-spread-root']",
      "useQuery({ queryKey: [...undeclared, 'part'] })",
    ])
    expect([...found].sort()).toEqual([
      'builder-root',
      'constant-root',
      'literal-root',
      'memo-root',
      'multi-line-root',
      'spread-root',
    ])
  })
})
