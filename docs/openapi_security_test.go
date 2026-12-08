package docs

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestOpenAPIV3Security(t *testing.T) {
	type requirements []map[string][]string
	var spec struct {
		Security   requirements                          `json:"security"`
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			SecuritySchemes map[string]struct {
				Type         string `json:"type"`
				Scheme       string `json:"scheme"`
				BearerFormat string `json:"bearerFormat"`
			} `json:"securitySchemes"`
		} `json:"components"`
	}
	raw, err := os.ReadFile("openapi-v3.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		method string
		path   string
		bearer bool
	}{
		{"get", "/avatars", false},
		{"post", "/avatars", true},
		{"get", "/citizen/{cpf}/notification-preferences", true},
		{"get", "/citizen/{cpf}/wallet", true},
		{"get", "/config/channels", false},
		{"get", "/health", false},
		{"get", "/notification-categories", false},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			rawOp, ok := spec.Paths[tc.path][tc.method]
			if !ok {
				t.Fatal("operation missing from OpenAPI v3")
			}
			var op struct {
				Security *requirements `json:"security"`
			}
			if err := json.Unmarshal(rawOp, &op); err != nil {
				t.Fatal(err)
			}
			security := spec.Security
			if op.Security != nil {
				security = *op.Security
			}
			if !tc.bearer {
				if len(security) != 0 {
					t.Errorf("security = %v; want no requirement", security)
				}
				return
			}
			want := requirements{{"bearerAuth": {}}}
			if !reflect.DeepEqual(security, want) {
				t.Errorf("security = %v; want %v", security, want)
			}
		})
	}

	t.Run("bearer_scheme", func(t *testing.T) {
		scheme := spec.Components.SecuritySchemes["bearerAuth"]
		if scheme.Type != "http" || scheme.Scheme != "bearer" || scheme.BearerFormat != "JWT" {
			t.Errorf("bearerAuth = %+v; want HTTP Bearer JWT", scheme)
		}
	})
}
