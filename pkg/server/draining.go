package server

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/cheetahbyte/soma/pkg/soma"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func writeDraining(w http.ResponseWriter) {
	const retrySeconds = 3
	w.Header().Set("Retry-After", strconv.Itoa(retrySeconds))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	json.NewEncoder(w).Encode(wire.Error{
		Provider:     false,
		Kind:         string(soma.ErrDraining),
		Status:       http.StatusServiceUnavailable,
		RetryAfterMS: retrySeconds * 1000,
		Message:      "soma: server is shutting down",
	})
}
