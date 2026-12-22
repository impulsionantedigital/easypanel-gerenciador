package main

import (
	"testing"
	"time"
)

func TestTzName(t *testing.T) {
	sp, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	for _, c := range []struct {
		loc  *time.Location
		want string
	}{
		{time.UTC, "UTC"},
		{sp, "America/Sao_Paulo"},
		{time.FixedZone("Bogus/Zone", 3600), "UTC"},
	} {
		if got := tzName(c.loc); got != c.want {
			t.Errorf("%s: got %q want %q", c.loc, got, c.want)
		}
	}
}
