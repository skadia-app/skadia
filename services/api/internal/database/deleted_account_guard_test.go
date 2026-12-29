package database

import (
	"regexp"
	"strings"
	"testing"
)

// contentReaderClass says why a query on content that accounts share does
// without the rule for deleted accounts.
type contentReaderClass string

const (
	// contentOwn is limited to content of the asking account.
	contentOwn contentReaderClass = "own"
	// contentCheckedElsewhere is reached only after the caller, or the rest of
	// the query, applied the rule.
	contentCheckedElsewhere contentReaderClass = "checked elsewhere"
	// contentUpkeep decides what to compute, store or delete. No response
	// contains it.
	contentUpkeep contentReaderClass = "upkeep"
)

// contentReadersWithoutRule lists the functions that read segments, published
// routes, places, regions, collections, what users wrote about them or who may
// see them, and call none of contentRuleFunc.
var contentReadersWithoutRule = map[string]contentReaderClass{
	"internal/agent/tools/rule_confirmation.go:ruleTargetNames":                             contentOwn,
	"internal/auth/export_tables.go:gdprExportTables":                                       contentOwn,
	"internal/database/lift_stats_db.go:recomputeLiftStatsTx":                               contentOwn,
	"internal/database/route_publications.go:loadRoutePublicationTargetForUpdateTx":         contentOwn,
	"internal/database/route_publications.go:loadRoutePublicationByOperationTx":             contentOwn,
	"internal/database/route_publications.go:loadRoutePublicationByIDTx":                    contentOwn,
	"internal/database/segment_versioning.go:authorizeSegmentOwnerTx":                       contentOwn,
	"internal/database/segment_zones.go:hideSegmentsInAreaTx":                               contentOwn,
	"internal/database/segment_zones.go:visibleSegmentsInAreaTx":                            contentOwn,
	"internal/database/segment_zones.go:authorizeSegmentExposureTx":                         contentOwn,
	"internal/database/segment_zones.go:confirmSegmentZoneOverlapTx":                        contentOwn,
	"internal/database/segments_create_delete.go:insertSegmentTx":                           contentOwn,
	"internal/database/segments_create_delete.go:ImportSegment":                             contentOwn,
	"internal/database/segments_create_delete.go:DeleteSegment":                             contentOwn,
	"internal/database/segments_publish.go:publishSegmentTx":                                contentOwn,
	"internal/database/segments_publish.go:ensureSegmentPublishAllowedTx":                   contentOwn,
	"internal/database/segment_change.go:segmentChangeKindRequiredTx":                       contentOwn,
	"internal/database/segments_update.go:lockSegmentForUpdateTx":                           contentOwn,
	"internal/database/target_collections.go:assertTargetCollectionOwnerTx":                 contentOwn,
	"internal/dataimport/inserter_overlays.go:targetOverlayRowImportable":                   contentOwn,
	"internal/database/object_access.go:ListObjectAccessScopes":                             contentOwn,
	"internal/database/object_access.go:RevokeObjectAccessGrants":                           contentOwn,
	"internal/database/object_access.go:validateObjectAccessScopeForShare":                  contentOwn,
	"internal/database/target_access.go:ValidateObjectAccessScopeForTargetOwner":            contentOwn,
	"internal/database/segment_versioning.go:trustedSegmentVersionCompatibilityEvidenceTx":  contentOwn,
	"internal/database/segment_versioning.go:insertSegmentVersionTx":                        contentOwn,
	"internal/database/segment_versioning.go:loadSegmentVersionTimelineTx":                  contentOwn,
	"internal/database/segment_versioning.go:loadSegmentRemovalOwnerStateTx":                contentOwn,
	"internal/database/segment_state.go:readSegmentEditState":                               contentOwn,
	"internal/database/segments_list.go:selectFrom":                                         contentCheckedElsewhere,
	"internal/database/segments_leaderboard.go:segmentLeaderboardScope":                     contentCheckedElsewhere,
	"internal/database/segments_leaderboard.go:leaderboardSQL":                              contentCheckedElsewhere,
	"internal/database/segments_detail.go:leaderboardSportsSQL":                             contentCheckedElsewhere,
	"internal/database/checkpoint_courses.go:GetCheckpointCourseExportMetadata":             contentCheckedElsewhere,
	"internal/database/target_places_regions.go:updateTargetObject":                         contentCheckedElsewhere,
	"internal/accesssql/governance.go:GovernanceGrantableSQL":                               contentCheckedElsewhere,
	"internal/database/target_collections.go:UpdateTargetCollection":                        contentCheckedElsewhere,
	"internal/accesssql/visibility.go:ActiveViewGrantSQL":                                   contentCheckedElsewhere,
	"internal/database/target_overlays.go:validateTargetOverlayVersion":                     contentCheckedElsewhere,
	"internal/database/target_overlays.go:CanManageTargetReports":                           contentCheckedElsewhere,
	"internal/database/target_overlays.go:targetOverlaySubjectOwnerUserID":                  contentCheckedElsewhere,
	"internal/database/target_overlays.go:AddTargetReportStatus":                            contentCheckedElsewhere,
	"internal/database/target_overlays.go:targetReportSelectSQL":                            contentCheckedElsewhere,
	"internal/database/governance.go:UpdateGovernanceScope":                                 contentCheckedElsewhere,
	"internal/database/governance.go:UpdateGovernanceScopeTargetBinding":                    contentCheckedElsewhere,
	"internal/accesssql/governance.go:governanceGrantedPermissionsSQL":                      contentCheckedElsewhere,
	"internal/accesssql/governance.go:GovernanceUserRoleSQL":                                contentCheckedElsewhere,
	"internal/database/governance.go:governanceScopeOwnedByTx":                              contentCheckedElsewhere,
	"internal/database/governance.go:requireGovernanceRoleGrantTx":                          contentCheckedElsewhere,
	"internal/database/segments_leaderboard.go:resolveSegmentLeaderboardGroup":              contentCheckedElsewhere,
	"internal/database/segment_versioning.go:segmentVersionBelongs":                         contentCheckedElsewhere,
	"internal/database/segments_detail.go:GetSegmentVersions":                               contentCheckedElsewhere, // visibleSegmentForResults checks access before listing periods.
	"internal/database/segments_effort_reads.go:GetSegmentPerformances":                     contentCheckedElsewhere,
	"internal/database/segments_query.go:activeSegmentVersionLateral":                       contentCheckedElsewhere,
	"internal/database/segments_query.go:referenceSegmentCourseVersionLateral":              contentCheckedElsewhere,
	"internal/database/lift_review_db.go:RecalculateActivityLifts":                          contentUpkeep,
	"internal/database/object_access.go:demoteSharedObjectsForScopeTx":                      contentUpkeep,
	"internal/database/segment_recalculation.go:lockSegmentRecalculationSeedTx":             contentUpkeep,
	"internal/database/segment_recalculation.go:insertSegmentRun":                           contentUpkeep,
	"internal/database/segment_recalculation.go:seedSegmentRecalculationActivitiesSQL":      contentUpkeep,
	"internal/database/segment_recalculation.go:lockSegmentRecalculationActivityTx":         contentUpkeep,
	"internal/database/segment_recalculation.go:listedSegmentJobsSQL":                       contentUpkeep,
	"internal/database/segment_versioning.go:LoadSegmentVersionSnapshotTx":                  contentUpkeep,
	"internal/database/segment_versioning.go:createSegmentRecalculationRunTx":               contentUpkeep,
	"internal/database/segment_rules.go:readCourseRules":                                    contentUpkeep,
	"internal/database/segments.go:GetSpatialCandidateSegments":                             contentUpkeep,
	"internal/database/segments.go:GetCheckpointCandidateSegments":                          contentUpkeep,
	"internal/database/segments_leaderboard.go:updateSegmentEffortRanksTx":                  contentUpkeep,
	"internal/database/segments_effort_writes.go:ImportedLiftSegmentIDs":                    contentUpkeep,
	"internal/database/segments_effort_writes.go:affectedSegmentIDs":                        contentUpkeep,
	"internal/database/segment_match_store.go:lockSegmentsOfEffortsTx":                      contentUpkeep,
	"internal/database/segments_lifts.go:findOrCreateImportedLiftSegment":                   contentUpkeep,
	"internal/database/target_overlays.go:addSegmentEffortObservations":                     contentUpkeep,
	"internal/database/target_object_state.go:makeTargetKindPrivateTx":                      contentUpkeep,
	"internal/database/target_object_state.go:lockOwnedTargetObjectsTx":                     contentUpkeep,
	"internal/database/target_object_state.go:insertTargetObjectProjectionsTx":              contentUpkeep,
	"internal/database/target_object_zones.go:confirmTargetObjectZoneOverlapTx":             contentUpkeep,
	"internal/database/target_collections.go:rebuildTargetCollectionSummariesTx":            contentUpkeep,
	"internal/database/segments_create_delete.go:IsImportedLift":                            contentUpkeep,
	"internal/database/counting_refresh.go:LoadCountingBatch":                               contentUpkeep,
	"internal/database/counting_refresh.go:expandAccountChanges":                            contentUpkeep,
	"internal/database/course_eligibility.go:syncActiveSegmentVersionEligibilitySnapshotTx": contentUpkeep,
	"internal/database/course_eligibility.go:RebuildSegmentCourseEligibilityProjectionTx":   contentUpkeep,
	"internal/database/gdpr.go:deleteUserDependentsTx":                                      contentUpkeep,
	"internal/database/gdpr_purge_table_cleanup.go:deleteUserDataPhase1":                    contentUpkeep,
	"internal/database/gdpr_routes.go:deleteUserRoutePublicationsTx":                        contentUpkeep,
	"internal/database/gdpr_routes.go:transferSharedVersionsTx":                             contentUpkeep,
	"internal/database/gdpr_targets.go:deleteUserTargetAccessTx":                            contentUpkeep,
	"internal/database/gdpr_targets.go:deleteUserTargetOverlaysTx":                          contentUpkeep,
	"internal/database/gdpr_targets.go:deleteUserTargetObjectsTx":                           contentUpkeep,
	"internal/dataimport/tables.go:ImportSkippedTableRationalesForGDPRGuard":                contentUpkeep,
	"internal/dataimport/conflicts.go:fkTargetExists":                                       contentUpkeep,
	"internal/enrichment/lift_enrich.go:clearStreamLifts":                                   contentUpkeep,
	"internal/enrichment/lift_enrich.go:loadOSMLiftCandidates":                              contentUpkeep,
	"internal/database/checkpoint_courses.go:rebuildCheckpointCourseProjectionTx":           contentUpkeep,
	"internal/database/course_eligibility.go:RebuildAllCourseEligibilityProjections":        contentUpkeep,
	"internal/database/course_eligibility.go:VerifyCourseEligibilityProjectionCoverage":     contentUpkeep,
	"internal/database/governance.go:rebuildGovernanceActorTargetProjectionTx":              contentUpkeep,
	"internal/database/governance.go:governanceTargetRightsSQL":                             contentUpkeep,
	"internal/accesssql/governance.go:GovernanceTargetOwnerSQL":                             contentUpkeep,
	"internal/database/rule_execution.go:StoredRuleSegment":                                 contentUpkeep,
	"internal/database/segments.go:GetSegmentEndpointsBatch":                                contentUpkeep,
	"internal/database/segments.go:segmentVersionsNearSQL":                                  contentUpkeep,
	"internal/database/segments_lifts.go:ensureImportedLiftSegment":                         contentUpkeep,
}

// contentRuleFunc are the functions that contain the rule for deleted accounts.
var contentRuleFunc = map[string]bool{
	"AccountNotDeletedSQL":                  true,
	"NoDeletedAccountSQL":                   true,
	"SegmentKeptSQL":                        true,
	"targetKeptSQL":                         true,
	"rideOnKeptSegmentSQL":                  true,
	"visibleSegmentAccessSQL":               true,
	"visibleSegmentAccessWithScopesSQL":     true,
	"ReadableSegmentSQL":                    true,
	"VisibleSegmentAccessForCurrentUserSQL": true,
	"visibleTargetObjectSQL":                true,
	"visibleTargetCollectionSQL":            true,
	"targetObjectVisibilityWhere":           true,
	"targetCollectionVisibilityWhere":       true,
	"publicCollectionMemberSQL":             true,
	"overlayVisibilitySQL":                  true,
}

// A new query on shared content uses one of the rules, or says here why it can
// do without. Like the test for efforts, it looks at whole functions.
func TestEveryReaderOfSharedContentHasTheRule(t *testing.T) {
	readRe := tableReadRe("segments", "route_course_publications", "target_places", "target_regions", "target_collections",
		"target_object_search_projection", "target_collection_summary_projection", "target_reports", "target_user_content",
		"target_activity_observations", "governance_scopes", "governance_scope_target_bindings", "governance_actor_target_projection",
		"object_access_scopes", "object_access_grants", "segment_versions")
	found := map[string]bool{}
	check := func(key string, rule bool) {
		found[key] = found[key] || !rule
		if _, ok := contentReadersWithoutRule[key]; !rule && !ok {
			t.Errorf("%s reads shared content without a rule for deleted accounts; use one or add it to contentReadersWithoutRule", key)
		}
	}
	forEachTableReader(t, readRe, contentRuleFunc, check)
	// SQL that ends where the code for places and regions adds the table name.
	namedRe := regexp.MustCompile(`(?i)(\bdelete\s+)?\b(?:from|join|using)\s+(?:%s|$)`)
	forEachTableReader(t, namedRe, contentRuleFunc, func(key string, rule bool) {
		if strings.HasPrefix(key, "internal/database/target_") || strings.HasPrefix(key, "internal/database/governance.go:") || strings.HasPrefix(key, "internal/accesssql/") {
			check(key, rule)
		}
	})
	for key := range contentReadersWithoutRule {
		if !found[key] {
			t.Errorf("%s no longer reads shared content without the rule; remove it from contentReadersWithoutRule", key)
		}
	}
}
