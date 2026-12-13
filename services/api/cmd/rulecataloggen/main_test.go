package main

import (
	"bytes"
	"os"
	"testing"
)

func TestCheckedInCatalog(t *testing.T) {
	got, err := os.ReadFile("../../" + output)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, generate()) {
		t.Fatal("run go run ./cmd/rulecataloggen from services/api")
	}
}
