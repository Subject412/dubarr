package api

import (
	"net/http"

	"github.com/Subject412/dubarr/backend/internal/probe"
)

// languageOption is one entry of the vocabulary the UI offers: the canonical
// ISO 639-1 code it stores and the display name it shows.
type languageOption struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type languagesResponse struct {
	Languages []languageOption `json:"languages"`
}

// handleLanguages serves the full language vocabulary from the one probe-owned
// table. It is derived from probe.Languages(), never from the current library or
// vault rows, so the UI cannot invent a code the write boundaries would refuse.
func (s *Service) handleLanguages(w http.ResponseWriter, _ *http.Request) {
	langs := probe.Languages()
	out := make([]languageOption, len(langs))
	for i, lang := range langs {
		out[i] = languageOption{Code: lang.Code, Name: lang.Name}
	}
	writeJSON(w, http.StatusOK, languagesResponse{Languages: out})
}
