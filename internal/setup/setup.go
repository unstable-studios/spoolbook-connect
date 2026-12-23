// Package setup reads the module's settings and checks them with spoolbook.
// Each problem comes back as a sentence for the page and the status, saying
// what to fix in Settings. Connect has no way for a module to put a message
// on its Extensions entry, so the module runs, sends nothing and says why
// there. No SDK imports.
package setup

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// The messages a person sees. They name the options by their Settings labels:
// token is "Library token", library "Library ID", spoolbook_url "Spoolbook address".
const (
	NotPaired        = "Pair with a Spoolbook library on the Connection tab. Nothing is sent until then."
	NoTokenNoLibrary = "Enter a library token and the library ID in Settings. Nothing is sent until then."
	NoToken          = "Enter a library token in Settings. Nothing is sent until then."
	NoLibrary        = "Enter the library ID in Settings. Nothing is sent until then."
	BadToken         = "Library token doesn't match a Spoolbook token (sbk_…). Copy it again from Spoolbook into Settings."
	BadLibrary       = "Library ID doesn't match a Spoolbook library ID. Copy it from Set up Prusa Connect in Spoolbook."
	BadURL           = "Spoolbook address isn't a plain https address. Fix it in Settings."
	Refused          = "Spoolbook refused the token for this library. Check Library token and Library ID in Settings, or create a new token in Spoolbook."
	NotSpoolbook     = "Spoolbook address doesn't answer like Spoolbook. Check it in Settings."
	Unreachable      = "Can't check the token with Spoolbook. Trying again."
	StoreDown        = "Can't read this module's records. Restart the module in Connect."
	PairRefused      = "Spoolbook refused this pairing's token. Disconnect and pair again."
	// TokenScope uses the words of spoolbook's Manage libraries. It is also
	// spoolbook.errors.tokenScope in ui/src/locales/en.json.
	TokenScope = "Library token's Access isn't “Update, list and add spools”. In Spoolbook, under Manage libraries, " +
		"create a token with that Access and enter it under Settings, Extensions, Spoolbook, Settings. " +
		"Or clear the token, restart the extension and pair."
)

// Waits are how long Probe waits between checks: while spoolbook can't
// answer, and while it refuses the settings. Each doubles to its max.
type Waits struct {
	Retry, RetryMax     time.Duration
	Refused, RefusedMax time.Duration
}

// DefaultWaits retry within 5 minutes, and recheck a refusal on the outbox's
// pause schedule (bridgekit.PauseBase to PauseMax).
var DefaultWaits = Waits{Retry: 15 * time.Second, RetryMax: 5 * time.Minute, Refused: 15 * time.Minute, RefusedMax: 6 * time.Hour}

// Client checks the settings and returns a client for them, or what to fix
// with nothing returned.
func Client(baseURL, token, library string) (*spoolbook.Client, string) {
	token, library = strings.TrimSpace(token), strings.TrimSpace(library)

	switch {
	case token == "" && library == "":
		return nil, NoTokenNoLibrary
	case token == "":
		return nil, NoToken
	case library == "":
		return nil, NoLibrary
	}

	if _, err := spoolbook.ParseBaseURL(baseURL); err != nil {
		return nil, BadURL
	}

	if !spoolbook.TokenFormat.MatchString(token) {
		return nil, BadToken
	}

	if !spoolbook.LibraryFormat.MatchString(library) {
		return nil, BadLibrary
	}

	client, err := spoolbook.New(baseURL, token, library)
	if err != nil {
		// New checks what's checked above; this is a check it gained since
		return nil, BadToken
	}

	return client, ""
}

// Checker asks spoolbook who the token is.
type Checker interface {
	Self(ctx context.Context) (spoolbook.Self, error)
}

// Probe checks the token until spoolbook takes it, and reports what to fix
// (empty once it's taken, TokenScope for one that can't list and add). It
// only reports: delivery runs beside it, and the outbox pauses on a refusal
// as it always has. A 429 that asks for longer than the next retry gets it.
// A refusal is checked again too, because it can clear with no change here
// (a role given back in spoolbook). Once the token is taken it hands taken
// (if set) who spoolbook says it is, and returns true; it returns false when
// ctx ends.
func Probe(ctx context.Context, c Checker, report func(string), taken func(spoolbook.Self), log *slog.Logger, w Waits) bool {
	retry, refused := w.Retry, w.Refused

	for {
		self, err := c.Self(ctx)
		if err == nil {
			// no scope: a spoolbook from before them, whose tokens do both
			switch self.Token.Scope {
			case spoolbook.ScopeUpdate, spoolbook.ScopeStation:
				report(TokenScope)
				log.Warn("the token can't list and add spools", "scope", self.Token.Scope)
			default:
				report("")
			}

			if taken != nil {
				taken(self)
			}

			return true
		}

		if ctx.Err() != nil {
			return false
		}

		var wait time.Duration

		var failure *spoolbook.Error
		if errors.As(err, &failure) && failure.Class != spoolbook.Retry {
			report(refusal(failure))
			log.Warn("spoolbook refused the settings", "status", failure.Status, "error", failure.Error(), "again in", refused.String())

			wait, refused = refused, min(refused*2, w.RefusedMax)
		} else {
			if failure != nil && failure.RetryAfter > retry {
				retry = failure.RetryAfter
			}

			report(Unreachable)
			log.Warn("could not check the token with spoolbook", "error", err.Error(), "again in", retry.String())

			wait, retry = retry, min(retry*2, w.RetryMax)
		}

		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return false
		}
	}
}

// refusal says what to fix for an answer that, most likely, won't change
// until the settings do.
func refusal(e *spoolbook.Error) string {
	switch {
	case e.Status == http.StatusUnauthorized, e.Status == http.StatusForbidden:
		return Refused
	case e.Status >= 300 && e.Status < 400 && e.Location != "":
		return "Spoolbook moved to " + e.Location + ". Enter that address as Spoolbook address in Settings."
	case e.Status >= 300 && e.Status < 400:
		return "Spoolbook moved. Enter its new address as Spoolbook address in Settings."
	default:
		return NotSpoolbook
	}
}
