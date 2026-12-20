package security

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"img-lite/internal/model"
)

func TestImageSafetyRequiresExplicitVerdictInStrictMode(t *testing.T) {
	for _, tc := range []struct {
		name, content   string
		strict, lenient bool
	}{
		{"safe", `{"safe":true}`, true, true},
		{"fenced safe", "```json\n{\"safe\":true}\n```", true, true},
		{"unsafe", `{"safe":false}`, false, false},
		{"empty", "", false, true},
		{"truncated", `{"safe":tru`, false, true},
		{"missing", `{"reason":"unknown"}`, false, true},
		{"null", `{"safe":null}`, false, true},
		{"string", `{"safe":"true"}`, false, true},
		{"conflicting", `{"safe":false,"safe":true}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": tc.content}}}})
			}))
			defer service.Close()
			for _, failOpen := range []bool{false, true} {
				cfg := model.SystemSettings{AIModEndpoint: service.URL, AIModAPIKey: "offline-fixture", AIModFailOpen: failOpen}
				want := tc.strict
				if failOpen {
					want = tc.lenient
				}
				err := CheckImageSafety(t.Context(), cfg, []byte("offline fixture"), "image/png")
				if (err == nil) != want {
					t.Errorf("failOpen=%t: want accepted=%t, got %v", failOpen, want, err)
				}
			}
		})
	}
}
