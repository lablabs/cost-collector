package api

import (
	"encoding/json"
	"net/http"
)

// ErrorResponse is the JSON body of every error answer of the API.
type ErrorResponse struct {
	Error string `json:"error"`
}

// writeError writes an ErrorResponse with the given status and message.
func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ErrorResponse{Error: msg})
}
