package database

import (
	"testing"
	"time"
)

func TestHealthLastDayKeepsExplicitDate(t *testing.T) {
	reader := healthRead{profile: &requestAccountProfile{Location: time.UTC}}
	for _, text := range []string{"0001-01-01", "2024-02-29", "2030-12-31"} {
		t.Run(text, func(t *testing.T) {
			date, err := time.Parse(time.DateOnly, text)
			if err != nil {
				t.Fatal(err)
			}
			got, err := reader.lastDay(t.Context(), &date)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(date) {
				t.Fatalf("explicit end date = %s, want %s", got.Format(time.DateOnly), text)
			}
		})
	}
}

func TestHealthLastDayDefaultsToAccountDay(t *testing.T) {
	for _, offset := range []int{-12, 0, 14} {
		location := time.FixedZone("test", offset*60*60)
		reader := healthRead{profile: &requestAccountProfile{Location: location}}
		before := time.Now().In(location).Format(time.DateOnly)
		got, err := reader.lastDay(t.Context(), nil)
		after := time.Now().In(location).Format(time.DateOnly)
		if err != nil {
			t.Fatal(err)
		}
		if day := got.Format(time.DateOnly); day != before && day != after {
			t.Errorf("offset %d: default end date = %s, want %s or %s", offset, day, before, after)
		}
		if got.Location() != time.UTC || got.Hour() != 0 || got.Minute() != 0 || got.Second() != 0 || got.Nanosecond() != 0 {
			t.Errorf("default end date is not midnight UTC: %s", got)
		}
	}
}
