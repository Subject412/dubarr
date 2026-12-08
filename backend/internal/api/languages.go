package api

import (
	"net/http"

	"github.com/Subject412/dubarr/backend/internal/probe"
)

// languageOption is one entry of the vocabulary the UI offers: the canonical
// ISO 639-1 code it stores, the ISO 639-3 code it displays (iso3) and the ISO
// 639-2/B code search also accepts (iso2b), plus the display name it shows.
// code stays the only stored value; the 3-letter codes are metadata. Aliases
// are the other spellings the same table accepts (alias codes and names); the
// UI compares a stored policy value through them using the server's
// normalisation rather than re-implementing it.
type languageOption struct {
	Code    string   `json:"code"`
	ISO3    string   `json:"iso3"`
	ISO2B   string   `json:"iso2b"`
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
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
		out[i] = languageOption{
			Code:    lang.Code,
			ISO3:    lang.ISO3,
			ISO2B:   lang.ISO2B,
			Name:    lang.Name,
			Aliases: lang.Aliases,
		}
	}
	writeJSON(w, http.StatusOK, languagesResponse{Languages: out})
}
