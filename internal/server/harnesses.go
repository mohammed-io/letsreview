package server

import (
	"encoding/json"
	"net/http"

	"github.com/mohammed-io/letsreview/internal/layergen"
)

// handleHarnesses reports the supported ACP harnesses and their setup
// status for the settings/providers page.
func (s *Server) handleHarnesses(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"harnesses": layergen.InspectHarnesses(r.Context()),
	})
}
