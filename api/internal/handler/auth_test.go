package handler

import (
	"testing"
	"time"
)

func TestRateLimiterWindow(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	l := newRateLimiter(2, time.Hour, func() time.Time { return now })
	if !l.allow("a") || !l.allow("a") {
		t.Fatal("limit zablokoval povolené požadavky")
	}
	if l.allow("a") {
		t.Fatal("třetí registrace v okně prošla")
	}
	if !l.allow("b") {
		t.Fatal("limit se sdílí mezi adresami")
	}
	now = now.Add(time.Hour)
	if !l.allow("a") {
		t.Fatal("okno se neobnovilo")
	}
}

func TestTokenEqual(t *testing.T) {
	if !tokenEqual("abc", "abc") || tokenEqual("abc", "abd") || tokenEqual("", "") || tokenEqual("x", "") {
		t.Fatal("porovnání tokenů nefunguje")
	}
}
