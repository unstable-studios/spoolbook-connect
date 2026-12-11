package connect

import (
	"errors"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
	"net/http"

	"github.com/unstable-studios/spoolbook-connect/internal/pairing"
)

// The pairing routes: connect to a spoolbook library with a code instead of
// a token copied into Settings. The token and the device code never leave
// the module.
func (rt *Routes) pairingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /pairing", rt.readPairing)
	mux.HandleFunc("POST /pairing", rt.guarded(rt.startPairing))
	mux.HandleFunc("DELETE /pairing", rt.guarded(rt.cancelPairing))
	mux.HandleFunc("POST /disconnect", rt.guarded(rt.disconnect))
}

func (rt *Routes) pairingReady(w http.ResponseWriter) bool {
	if rt.Pairing == nil {
		refuse(w, http.StatusServiceUnavailable, "starting", "Starting. Try again in a moment.")
		return false
	}

	return true
}

func (rt *Routes) readPairing(w http.ResponseWriter, r *http.Request) {
	noStore(w)

	if !rt.pairingReady(w) {
		return
	}

	v, err := rt.Pairing.View(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't read the pairing. Try again.")
		return
	}

	answer(w, http.StatusOK, v)
}

func (rt *Routes) startPairing(w http.ResponseWriter, r *http.Request) {
	noStore(w)

	if !rt.pairingReady(w) {
		return
	}

	v, err := rt.Pairing.Begin(r.Context(), rt.background())

	switch {
	case errors.Is(err, pairing.ErrSettings):
		refuse(w, http.StatusConflict, "settings", "A library token is entered in Settings. Remove it to pair instead.")
	case errors.Is(err, pairing.ErrPaired):
		refuse(w, http.StatusConflict, "paired", "Already paired. Disconnect first to pair with another library.")
	case err != nil:
		// the error names spoolbook's answer, never a code or a token
		rt.log().Warn("could not start pairing", "error", err)

		var e *spoolbook.Error

		switch {
		case errors.As(err, &e) && e.Status == http.StatusTooManyRequests:
			refuse(w, http.StatusTooManyRequests, "busy", "Spoolbook has too many codes waiting. Try again in 10 minutes.")
		case errors.As(err, &e) && e.Status != 0:
			refuse(w, http.StatusBadGateway, "spoolbook", "Spoolbook refused a code. Check the address in Settings and try again.")
		default:
			refuse(w, http.StatusBadGateway, "spoolbook", "Couldn't reach Spoolbook. Check the address in Settings and try again.")
		}
	default:
		answer(w, http.StatusOK, v)
	}
}

func (rt *Routes) cancelPairing(w http.ResponseWriter, r *http.Request) {
	if !rt.pairingReady(w) {
		return
	}

	if err := rt.Pairing.Cancel(r.Context()); err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't cancel the code. Try again.")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (rt *Routes) disconnect(w http.ResponseWriter, r *http.Request) {
	if !rt.pairingReady(w) {
		return
	}

	switch err := rt.Pairing.Unpair(r.Context(), rt.background()); {
	case errors.Is(err, pairing.ErrSettings):
		refuse(w, http.StatusConflict, "settings", "The library token is entered in Settings. Remove it there.")
	case errors.Is(err, pairing.ErrNotPaired):
		refuse(w, http.StatusConflict, "not-paired", "Not paired with a library.")
	case err != nil:
		refuse(w, http.StatusBadGateway, "store", "Can't disconnect. Try again.")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
