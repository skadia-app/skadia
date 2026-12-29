package sport

import "testing"

// Each character represents all eight modifier states for one sport/subtype.
// '-' means excluded, 'm' matched, and 'r' matched and ranked.
func TestCourseEligibilityMatrix(t *testing.T) {
	mountain, dog := "mountain", "canicross"
	// The previous implementation produced just 17 distinct vectors. Each
	// group has six entries in order: unset, empty, set with NULL, parent,
	// subtype, and animal-assisted subtype.
	vectors := []string{
		"-------------------rrrrrrrrrrrrrr--------------------------------------------------------------------------------------------------------------", // a
		"-----------------------------------------------------------------------------------------------------------------------------------------------", // b
		"---------------------r-------------------------------------------------------------------------------------------------------------------------", // c
		"--------r--------------------------------------------------------------------------------------------------------------------------------------", // d
		"rrrrrrrrmrrrrrrrrrr----------------------r----------------------------------r----------------------------------------r-------------------------", // e
		"rrrrrrrrmrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrmrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrr", // f
		"-------------------------------------------------------------------------------------------------------------------------rrrrrrrrr-------------", // g
		"-------------------------------------------------------------------------------------------------------rrrrrrrmrrr-----------------------------", // h
		"----------------------------------------------------------------------------------------------------------------------rrr----------------------", // i
		"-------------------mmmmmmmmmmmmmm--------------------------------------------------------------------------------------------------------------", // j
		"---------------------m-------------------------------------------------------------------------------------------------------------------------", // k
		"--------m--------------------------------------------------------------------------------------------------------------------------------------", // l
		"mmmmmmmmmmmmmmmmmmm----------------------m----------------------------------m----------------------------------------m-------------------------", // m
		"mmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmm", // n
		"-------------------------------------------------------------------------------------------------------------------------mmmmmmmmm-------------", // o
		"-------------------------------------------------------------------------------------------------------mmmmmmmmmmm-----------------------------", // p
		"----------------------------------------------------------------------------------------------------------------------mmm----------------------", // q
	}
	matrix := map[string]string{
		"standard":    "abbacdebbacdfbbacdgbbacdhbbacdibbacd",
		"trail":       "abbacdebbacdfbbacdgbbacdhbbacdibbacd",
		"lap":         "abbacdebbacdfbbacdgbbacdhbbacdibbacd",
		"wintersport": "bbbacdbbbacdbbbacdbbbacdbbbacdbbbacd",
		"wassersport": "bbbacdbbbacdbbbacdbbbacdbbbacdbbbacd",
		"lift":        "jbbjklmbbjklnbbjklobbjklpbbjklqbbjkl",
	}
	buckets := ActivityTraitBuckets()
	for _, kind := range generatedSegmentProjectionSegmentTypes {
		for g, group := range []string{"bike", "foot", "generic", "paddle", "ski", "swim"} {
			for i, predicates := range [][]Predicate{nil, {}, nil, {{Sport: "cycling"}}, {{Sport: "cycling", SubType: &mountain}}, {{Sport: "running", SubType: &dog}}} {
				input := testCourseEligibilityInput(kind.Key, group, predicates, i != 0)
				keys := matrix[kind.Key]
				if len(keys) != 36 {
					t.Fatalf("missing matrix for %s", kind.Key)
				}
				vector := vectors[keys[g*6+i]-'a']
				if len(buckets) != len(vector)*8 {
					t.Fatalf("got %d trait buckets, want %d", len(buckets), len(vector)*8)
				}
				for j, bucket := range buckets {
					got := CourseEligibilityForBucket(input, bucket.Key)
					if CourseMatchesBucket(input, bucket.Key) != got.MatchAllowed {
						t.Fatalf("%s/%s predicates %d, %s: preselection disagrees with match", kind.Key, group, i, bucket.Key)
					}
					want := vector[j/8]
					if got.MatchAllowed != (want != '-') || got.RankAllowed != (want == 'r') {
						t.Fatalf("%s/%s predicates %d, %s: match=%t rank=%t, want %c", kind.Key, group, i, bucket.Key, got.MatchAllowed, got.RankAllowed, want)
					}
				}
			}
		}
	}
}

func TestCourseEligibilityHashes(t *testing.T) {
	mountain := "mountain"
	checkpoint := testCourseEligibilityInput("standard", "foot", []Predicate{{Sport: "running"}}, true)
	checkpoint.ElevationKind = "flat"
	lift := testCourseEligibilityInput("lift", "generic", nil, false)
	lift.ElevationKind = "uphill"
	for _, tc := range []struct {
		name             string
		input            CourseEligibilityInput
		sport, sub, want string
	}{
		{"checkpoint", checkpoint, "running", "", "sha256:0286551852a797c841240fcb090f03a2841dbbf7eb32b202062463ed9b604b35"},
		{"lift", lift, "alpine_skiing", "", "sha256:4ae9388f96075280f298f095ac42d9811bd8e2ae4904d0419bc3a5576e6fe818"},
		{"subtype", testCourseEligibilityInput("trail", "bike", []Predicate{{Sport: "cycling", SubType: &mountain}}, true), "cycling", "mountain", "sha256:1115a5c77487b280676e798c2e1662ef39170e6ebf5cfc4f59f5b70c696be7b9"},
		{"wildcard", testCourseEligibilityInput("standard", "generic", nil, false), "generic", "", "sha256:85e517384281f814269485ab54c9cd310b414daa833e79c92662768e9d8b9fc5"},
	} {
		key, ok := ActivityTraitBucketKeyForActivityLegacyCandidate(tc.sport, tc.sub, ActivityModifierState{})
		if !ok {
			t.Errorf("no bucket for %s", tc.name)
			continue
		}
		if got := CourseEligibilityForBucket(tc.input, key).SourceHash; got != tc.want {
			t.Errorf("%s hash = %q, want %q", tc.name, got, tc.want)
		}
	}
}
