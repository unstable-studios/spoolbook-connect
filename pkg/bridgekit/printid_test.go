package bridgekit

import (
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

func TestPrintID(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	a := bridgekit.PrintID("printer-1", "job-1", at, "0")
	if len(a) != 64 || !spoolbook.PrintIDFormat.MatchString(a) {
		t.Fatalf("bridgekit.PrintID = %q, not 64 hex", a)
	}

	if a != bridgekit.PrintID("printer-1", "job-1", at.In(time.FixedZone("CET", 3600)), "0") {
		t.Error("not stable across time zones")
	}

	for _, other := range []string{
		bridgekit.PrintID("printer-1", "job-1", at, "1"),
		bridgekit.PrintID("printer-2", "job-1", at, "0"),
		bridgekit.PrintID("printer-1", "job-2", at, "0"),
		bridgekit.PrintID("printer-1j", "ob-1", at, "0"),
		// the printer reused its job id after a reset
		bridgekit.PrintID("printer-1", "job-1", at.Add(time.Hour), "0"),
	} {
		if other == a {
			t.Errorf("collision: %s", other)
		}
	}

	// sha256 of "printer-1", NUL, "job-1", NUL, "2026-11-19T10:00:00Z", NUL,
	// "0", checked with Python's hashlib
	if want := "3d32348b017d89267a8b35f9ce66642304f1b4422e3d43af130e6b860fa15221"; a != want {
		t.Errorf("bridgekit.PrintID = %s, want %s", a, want)
	}
}
