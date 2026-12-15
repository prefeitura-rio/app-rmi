package docs

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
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
	file := os.Getenv("RMI_TEST_OPENAPI_V3")
	if file == "" {
		file = "openapi-v3.json"
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}

	bearer := requirements{{"bearerAuth": {}}}
	optionalBearer := requirements{{"bearerAuth": {}}, {}}
	for _, tc := range []struct {
		method string
		path   string
		want   requirements
	}{
		{"get", "/avatars", nil},
		{"post", "/avatars", bearer},
		{"get", "/citizen/{cpf}/notification-preferences", bearer},
		{"get", "/citizen/{cpf}/wallet", bearer},
		{"get", "/config/channels", nil},
		{"get", "/health", nil},
		{"get", "/maintenance-request/{protocolo}", optionalBearer},
		{"get", "/mobilidade/inspection/people/{cpf}", bearer},
		{"get", "/mobilidade/inspection/vehicles", bearer},
		{"get", "/notification-categories", nil},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			rawOp, ok := spec.Paths[tc.path][tc.method]
			if !ok {
				t.Fatal("operation missing from OpenAPI v3")
			}
			var op struct {
				Security   *requirements `json:"security"`
				Parameters []struct {
					In   string `json:"in"`
					Name string `json:"name"`
				} `json:"parameters"`
			}
			if err := json.Unmarshal(rawOp, &op); err != nil {
				t.Fatal(err)
			}
			security := spec.Security
			if op.Security != nil {
				security = *op.Security
			}
			if len(security) != len(tc.want) || (len(security) > 0 && !reflect.DeepEqual(security, tc.want)) {
				t.Errorf("security = %v; want %v", security, tc.want)
			}
			for _, param := range op.Parameters {
				if param.In == "header" && strings.EqualFold(param.Name, "Authorization") {
					t.Error("Authorization must be declared by a security scheme, not a header parameter")
				}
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
