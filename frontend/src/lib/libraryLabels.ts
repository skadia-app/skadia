// frontend/src/lib/libraryLabels.ts

import type { FileType } from '@/api/shadowfs'
import { i18n } from '@/i18n/i18n'

// Labels are resolved on access so they follow the active UI language.

// ── Variable definitions per FileType ─────────────────────────────────────
// IMPORTANT: Keep in sync with backend activity tags in
// services/api/internal/shadowfs/activity_schema_tags.go and path rendering in
// services/api/internal/shadowfs/schema.go.
// Any new variable added on the backend MUST also be added here.

export interface VarDef {
  key: string
  label: string
}

const l = (key: string) => i18n.t(key)

const TYPE_VARIABLE_KEYS: Record<FileType, readonly (readonly [key: string, labelKey: string])[]> = {
  activity: [
    ['{year}', 'year'],
    ['{month}', 'month'],
    ['{day}', 'day'],
    ['{time}', 'time'],
    ['{format}', 'format'],
    ['{sport}', 'sport'],
    ['{subCategory}', 'subCategory'],
    ['{modifiers}', 'modifiers'],
    ['{city}', 'city'],
    ['{country}', 'country'],
    ['{title}', 'title'],
    ['{distance_km}', 'distanceKm'],
    ['{duration_h}', 'durationH'],
    ['{elevation_m}', 'elevationM'],
  ],
  media: [
    ['{year}', 'year'],
    ['{month}', 'month'],
    ['{day}', 'day'],
    ['{time}', 'time'],
    ['{title}', 'title'],
    ['{parent_type}', 'parentType'],
    ['{parent_name}', 'parentName'],
    ['{camera}', 'camera'],
    ['{width}', 'width'],
    ['{height}', 'height'],
  ],
  document: [
    ['{year}', 'year'],
    ['{month}', 'month'],
    ['{day}', 'day'],
    ['{category}', 'category'],
    ['{title}', 'title'],
    ['{parent_type}', 'parentType'],
    ['{parent_name}', 'parentName'],
  ],
  health: [
    ['{year}', 'year'],
    ['{month}', 'month'],
    ['{day}', 'day'],
    ['{type}', 'type'],
  ],
  route: [
    ['{sport}', 'sport'],
    ['{title}', 'title'],
    ['{distance_km}', 'distanceKm'],
    ['{elevation_m}', 'elevationM'],
    ['{difficulty}', 'difficulty'],
  ],
}

export function getTypeVariables(type: FileType): VarDef[] {
  return TYPE_VARIABLE_KEYS[type].map(([key, labelKey]) => ({ key, label: l(`libraryLabels.variables.${labelKey}`) }))
}

export const EXAMPLE_VALUES: Record<string, string> = {
  '{year}': '2024',
  '{month}': '03',
  '{day}': '15',
  '{time}': '1430',
  '{format}': 'fit',
  '{sport}': 'cycling',
  '{subCategory}': 'mountain',
  '{modifiers}': 'electric_virtual',
  '{city}': 'Berlin',
  '{country}': 'DE',
  '{title}': 'Feierabendrunde',
  '{distance_km}': '42',
  '{duration_h}': '0002-00',
  '{elevation_m}': '850',
  '{parent_type}': 'activity',
  '{parent_name}': 'Feierabendrunde',
  '{camera}': 'Nikon-Z6',
  '{width}': '5504',
  '{height}': '3096',
  '{category}': 'rechnung',
  '{type}': 'hrv',
  '{difficulty}': 'T3',
}

export const FILE_TYPE_ORDER: FileType[] = ['activity', 'media', 'document', 'health', 'route']

export const LIB_LABELS = {
  // Library-Dir
  get libraryDirPrefix() {
    return l('libraryLabels.labels.libraryDirPrefix')
  },
  get libraryDirManagedByAdmin() {
    return l('libraryLabels.labels.libraryDirManagedByAdmin')
  },
  get libraryDirNotApplicableS3() {
    return l('libraryLabels.labels.libraryDirNotApplicableS3')
  },

  // File-Schemas
  get schemaAdminManaged() {
    return l('libraryLabels.labels.schemaAdminManaged')
  },
  get schemaS3Inactive() {
    return l('libraryLabels.labels.schemaS3Inactive')
  },

  // Admin-Library-Tab
  get adminTabTitle() {
    return l('libraryLabels.labels.adminTabTitle')
  },
  get toggleUserCanEditDirName() {
    return l('libraryLabels.labels.toggleUserCanEditDirName')
  },
  get toggleUserCanEditSchemas() {
    return l('libraryLabels.labels.toggleUserCanEditSchemas')
  },
  get hintDirEditDisabledS3() {
    return l('libraryLabels.labels.hintDirEditDisabledS3')
  },
  get buttonBulkRename() {
    return l('libraryLabels.labels.buttonBulkRename')
  },
  get bulkRenameConfirmTitle() {
    return l('libraryLabels.labels.bulkRenameConfirmTitle')
  },
  get bulkRenameConfirmLabel() {
    return l('libraryLabels.labels.bulkRenameConfirmLabel')
  },
  // Template with {ft} placeholder — replaced at call-site via .replace('{ft}', ft).
  // Future i18n framework (e.g. i18next) natively supports this pattern.
  get bulkRenameConfirmMessage() {
    return l('libraryLabels.labels.bulkRenameConfirmMessage')
  },

  // Toasts
  get toastSaved() {
    return l('libraryLabels.labels.toastSaved')
  },
  get toastRenameStarted() {
    return l('libraryLabels.labels.toastRenameStarted')
  },
  get toastBulkAlreadyRunning() {
    return l('libraryLabels.labels.toastBulkAlreadyRunning')
  },
  get toastLibraryDirTaken() {
    return l('libraryLabels.labels.toastLibraryDirTaken')
  },
  get toastLibraryDirClashesUUID() {
    return l('libraryLabels.labels.toastLibraryDirClashesUUID')
  },
  get toastError() {
    return l('common.error')
  },
  get unknownErrorFallback() {
    return l('common.unknownError')
  },

  // Schema effective-value hint
  get schemaEffectiveLabel() {
    return l('libraryLabels.labels.schemaEffectiveLabel')
  },
  get schemaAdminDefaultHint() {
    return l('libraryLabels.labels.schemaAdminDefaultHint')
  },

  // Common action buttons
  get saveButton() {
    return l('common.save')
  },
  get savingButton() {
    return l('common.saving')
  },
  get discardButton() {
    return l('libraryLabels.labels.discardButton')
  },
  get closeButton() {
    return l('common.close')
  },

  // UserLibraryDirDialog
  get editLibraryDirMenuItem() {
    return l('libraryLabels.labels.editLibraryDirMenuItem')
  },
  get effectiveLabel() {
    return l('libraryLabels.labels.effectiveLabel')
  },
  get resetToUUIDHint() {
    return l('libraryLabels.labels.resetToUUIDHint')
  },
  get executeRenameButton() {
    return l('libraryLabels.labels.executeRenameButton')
  },
  get renameJobBackgroundHint() {
    return l('libraryLabels.labels.renameJobBackgroundHint')
  },
  get loadLibraryDirErrorTitle() {
    return l('libraryLabels.labels.loadLibraryDirErrorTitle')
  },

  // FileSchemaSettings — section
  get fileSchemaSectionTitle() {
    return l('libraryLabels.labels.fileSchemaSectionTitle')
  },
  get fileSchemaSectionDescription() {
    return l('libraryLabels.labels.fileSchemaSectionDescription')
  },
  get fileSchemaAvailableVars() {
    return l('libraryLabels.labels.fileSchemaAvailableVars')
  },
  get fileSchemaTemplateLabel() {
    return l('libraryLabels.labels.fileSchemaTemplateLabel')
  },
  get fileSchemaInsertVariable() {
    return l('libraryLabels.labels.fileSchemaInsertVariable')
  },
  get fileSchemaPreview() {
    return l('libraryLabels.labels.fileSchemaPreview')
  },
  get fileSchemaToastSaved() {
    return l('libraryLabels.labels.fileSchemaToastSaved')
  },
  get fileSchemaErrorLoad() {
    return l('libraryLabels.labels.fileSchemaErrorLoad')
  },
  get fileSchemaErrorSave() {
    return l('libraryLabels.labels.fileSchemaErrorSave')
  },

  // FileSchemaSettings — library dir subsection
  get libraryDirSectionTitle() {
    return l('libraryLabels.labels.libraryDirSectionTitle')
  },
  get libraryDirSectionDesc() {
    return l('libraryLabels.labels.libraryDirSectionDesc')
  },
  libraryDirInputPlaceholder: 'skadia-library',
  get libraryDirToastSaved() {
    return l('libraryLabels.labels.libraryDirToastSaved')
  },
} as const
