package connect

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/internal/pairing"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
)

const pairedToken = "sbk_0123456789abcdef_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"

func withPairing(t *testing.T, fromSettings bool) (*Routes, http.Handler, string, *int) {
	t.Helper()

	rt, h := newRoutes()
	stopped := 0
	rt.Pairing = &pairing.Manager{
		KV: rt.KV, URL: "https://spoolbook.example", FromSettings: fromSettings,
		Connect: func(pairing.Paired) {}, Disconnect: func() { stopped++ },
		// a revoke has nowhere to go in a test: it waits for the test to end
		Wait: func(context.Context, time.Duration) bool { return false },
	}

	var tok struct{ Token string }
	_ = json.Unmarshal(do(h, http.MethodGet, "/token", "", "").Body.Bytes(), &tok)

	return rt, h, "?token=" + tok.Token, &stopped
}

func TestPairingRoutes(t *testing.T) {
	t.Parallel()

	rt, h, q, stopped := withPairing(t, false)
	ctx := context.Background()

	w := do(h, http.MethodGet, "/pairing", "", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"none"`) {
		t.Fatalf("unpaired: %d %s", w.Code, w.Body)
	}

	if w := do(h, http.MethodPost, "/disconnect"+q, "application/json", "{}"); w.Code != http.StatusConflict {
		t.Fatalf("disconnect unpaired: %d", w.Code)
	}

	_ = bridgekit.PutJSON(ctx, rt.KV, "pairing", pairing.Paired{
		URL: "https://spoolbook.example", Token: pairedToken, Library: "lib_0123456789abcdef", LibraryName: "Shop",
	})

	w = do(h, http.MethodGet, "/pairing", "", "")
	if !strings.Contains(w.Body.String(), `"state":"paired"`) || !strings.Contains(w.Body.String(), "Shop") {
		t.Fatalf("paired: %s", w.Body)
	}

	if strings.Contains(w.Body.String(), "sbk_") {
		t.Fatalf("the answer carries the token: %s", w.Body)
	}

	for _, path := range []string{"/disconnect", "/pairing"} {
		if w := do(h, http.MethodPost, path, "application/json", "{}"); w.Code != http.StatusForbidden {
			t.Fatalf("%s without the token: %d", path, w.Code)
		}
	}

	if w := do(h, http.MethodPost, "/disconnect"+q, "application/json", "{}"); w.Code != http.StatusNoContent {
		t.Fatalf("disconnect: %d %s", w.Code, w.Body)
	}

	if *stopped != 1 {
		t.Fatal("sending didn't stop")
	}

	if w := do(h, http.MethodGet, "/pairing", "", ""); !strings.Contains(w.Body.String(), `"state":"none"`) {
		t.Fatalf("after disconnect: %s", w.Body)
	}
}

func TestPairingRefusedWhenSettingsHoldAToken(t *testing.T) {
	t.Parallel()

	_, h, q, _ := withPairing(t, true)

	if w := do(h, http.MethodGet, "/pairing", "", ""); !strings.Contains(w.Body.String(), `"state":"settings"`) {
		t.Fatalf("view: %s", w.Body)
	}

	for _, path := range []string{"/pairing", "/disconnect"} {
		if w := do(h, http.MethodPost, path+q, "application/json", "{}"); w.Code != http.StatusConflict {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
}
