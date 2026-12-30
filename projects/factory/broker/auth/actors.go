package auth

import (
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
)

// RefuseActors answers 403 to an actor JWT, whatever the allowlists of next say.
// Substrate adds such a token to each call from a sandbox. The claims are not
// verified: they can only refuse a call.
func RefuseActors(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The gateway can use either header, so each value counts.
		tokens := slices.Clone(r.Header.Values("X-Api-Key"))
		for _, value := range r.Header.Values("Authorization") {
			_, token, _ := strings.Cut(value, " ")
			tokens = append(tokens, token)
		}
		if slices.ContainsFunc(tokens, namesActor) {
			logger.Warn("actor JWT refused", "path", r.URL.Path)
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func namesActor(token string) bool {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Subject string          `json:"sub"`
		Actor   json.RawMessage `json:"actor.ate.dev"`
	}
	return json.Unmarshal(raw, &claims) == nil && (claims.Actor != nil || strings.HasPrefix(claims.Subject, "actor/"))
}
