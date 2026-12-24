package database

import (
	"os"
	"strings"
	"testing"
)

// The ML service cannot use the condition of the API, so its query repeats it.
func TestClusteringQueryLeavesOutTransitions(t *testing.T) {
	query, err := os.ReadFile("../../../ml/analytics/clustering.sql")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(query), "AND a"+hasSportSQL) {
		t.Errorf("clustering.sql lacks the condition a%s", hasSportSQL)
	}
}
