package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// DEV-1058: the error of a MongoDB duplicate key error (E11000) repeats the values of the unique
// index, and for chat_memory and phone_verifications those are the phone and the CPF of the citizen.
// These tests run against a real MongoDB with synthetic data: the collisions come from requests
// that arrive at the same time, which is the only way the routes reach the E11000 branch.

// Synthetic personal data (never real): a CPF with valid check digits and a phone with DDI. `go test ./...`
// runs the packages at the same time against the same database, so the values are not shared with the
// tests of the other packages (internal/utils has its own).
const (
	dupKeyCPF       = "00000010073"
	dupKeyDDI       = "55"
	dupKeyDDD       = "21"
	dupKeyValor     = "900000001"
	dupKeyPhone     = dupKeyDDI + dupKeyDDD + dupKeyValor
	dupKeyBurst     = 32
	dupKeyMaxRounds = 25
)

// dupKeyForbidden is what must never appear in a log, a span or a response: the key values and the
// text the driver builds around them.
var dupKeyForbidden = []string{dupKeyCPF, dupKeyPhone, dupKeyValor, "dup key", "E11000", "duplicate key error collection"}

// ensureUniqueIndex creates the unique index the route depends on (idempotent: the index
// maintenance of the API creates the same one).
func ensureUniqueIndex(t *testing.T, collection, name string, keys bson.D) {
	t.Helper()
	_, err := config.MongoDB.Collection(collection).Indexes().CreateOne(context.Background(), mongo.IndexModel{
		Keys:    keys,
		Options: options.Index().SetName(name).SetUnique(true),
	})
	require.NoError(t, err, "unique index %s on %s", name, collection)
}

// observeTelemetry sends the global logger and the global tracer provider to in-memory recorders.
func observeTelemetry(t *testing.T) (*observer.ObservedLogs, *tracetest.SpanRecorder) {
	t.Helper()

	core, logs := observer.New(zapcore.DebugLevel)
	previousLogger := logging.Logger
	logging.Logger = logging.NewSafeLogger(zap.New(core))

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previousProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)

	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		_ = provider.Shutdown(context.Background())
		logging.Logger = previousLogger
	})
	return logs, recorder
}

// requireNoKeyValuesInTelemetry fails when a log entry or a span holds one of the forbidden texts,
// wherever it is: message, field, span name, attribute, event, exception message or status.
func requireNoKeyValuesInTelemetry(t *testing.T, logs *observer.ObservedLogs, recorder *tracetest.SpanRecorder, forbidden []string) {
	t.Helper()

	for _, entry := range logs.All() {
		text := entry.Message + " " + fmt.Sprint(entry.ContextMap())
		for _, secret := range forbidden {
			assert.NotContains(t, text, secret, "log %q", entry.Message)
		}
	}

	for _, span := range recorder.Ended() {
		var parts []string
		parts = append(parts, span.Name(), span.Status().Description)
		for _, kv := range span.Attributes() {
			parts = append(parts, string(kv.Key), kv.Value.Emit())
		}
		for _, event := range span.Events() {
			parts = append(parts, event.Name)
			for _, kv := range event.Attributes {
				parts = append(parts, string(kv.Key), kv.Value.Emit())
			}
		}
		text := strings.Join(parts, " ")
		for _, secret := range forbidden {
			assert.NotContains(t, text, secret, "span %q", span.Name())
		}
	}
}

// burst sends n identical requests at the same time and returns their status codes and bodies.
func burst(n int, router http.Handler, method, target string, body []byte) (codes []int, bodies []string) {
	codes = make([]int, n)
	bodies = make([]string, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := httptest.NewRequest(method, target, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			<-start
			router.ServeHTTP(w, req)
			codes[i] = w.Code
			bodies[i] = w.Body.String()
		}(i)
	}
	close(start)
	wg.Wait()
	return codes, bodies
}

func TestCreateMemory_DuplicateKeyRace_DoesNotRecordPhoneInLogOrSpan(t *testing.T) {
	const (
		indexName = "phone_number_1_memory_name_1"
		warnMsg   = "duplicate memory name for phone number"
	)
	ctx := context.Background()
	collection := config.AppConfig.ChatMemoryCollection
	ensureUniqueIndex(t, collection, indexName, bson.D{{Key: "phone_number", Value: 1}, {Key: "memory_name", Value: 1}})
	cleanup := func() {
		_, err := config.MongoDB.Collection(collection).DeleteMany(ctx, bson.M{"phone_number": dupKeyPhone})
		require.NoError(t, err)
	}
	cleanup()
	t.Cleanup(cleanup)

	logs, recorder := observeTelemetry(t)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/v1/memory/:phone_number", CreateMemory)

	// Requests for the same name that arrive together pass the "already exists" check at the
	// same time, and the unique index rejects all but one of them: that is the E11000 branch.
	reachedIndex := func() bool { return logs.FilterMessage(warnMsg).Len() > 0 }
	for round := 0; round < dupKeyMaxRounds && !reachedIndex(); round++ {
		body, err := json.Marshal(map[string]string{
			"memory_name": fmt.Sprintf("dev1058-memoria-%d", round),
			"description": "memoria sintetica",
			"relevance":   "low",
			"memory_type": "base",
			"value":       "valor sintetico",
		})
		require.NoError(t, err)

		codes, bodies := burst(dupKeyBurst, router, http.MethodPost, "/v1/memory/"+dupKeyPhone, body)

		created := 0
		for i, code := range codes {
			switch code {
			case http.StatusCreated:
				created++
			case http.StatusConflict:
				assert.JSONEq(t, `{"error":"Memory name already exists for this phone number"}`, bodies[i])
			default:
				t.Fatalf("status %d (body %s), want 201 or 409", code, bodies[i])
			}
		}
		assert.Equal(t, 1, created, "exactly one request creates the memory")
	}
	require.True(t, reachedIndex(), "no request reached the unique index in %d rounds of %d", dupKeyMaxRounds, dupKeyBurst)

	for _, entry := range logs.FilterMessage(warnMsg).All() {
		fields := entry.ContextMap()
		assert.EqualValues(t, 11000, fields["mongo_error_code"])
		assert.Equal(t, indexName, fields["mongo_index"])
		assert.Equal(t, "write exception: write errors: [duplicate key error (code 11000, index "+indexName+")]", fields["error"])
	}
	requireNoKeyValuesInTelemetry(t, logs, recorder, dupKeyForbidden)
}

func TestUpdateSelfDeclaredPhone_DuplicateKeyRace_DoesNotRecordCPFOrPhone(t *testing.T) {
	const (
		indexName = "cpf_1_phone_number_1"
		failMsg   = "failed to create phone verification"
		failBody  = "Failed to start phone verification: a verification for this phone number is already in progress"
	)
	ctx := context.Background()
	collection := config.AppConfig.PhoneVerificationCollection
	ensureUniqueIndex(t, collection, indexName, bson.D{{Key: "cpf", Value: 1}, {Key: "phone_number", Value: 1}})
	cleanup := func() {
		_, err := config.MongoDB.Collection(collection).DeleteMany(ctx, bson.M{"cpf": dupKeyCPF})
		require.NoError(t, err)
	}
	cleanup()
	t.Cleanup(cleanup)

	logs, recorder := observeTelemetry(t)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.PUT("/v1/citizen/:cpf/phone", UpdateSelfDeclaredPhone)

	body, err := json.Marshal(map[string]string{"ddi": dupKeyDDI, "ddd": dupKeyDDD, "valor": dupKeyValor})
	require.NoError(t, err)

	// Every request deletes the verifications of the CPF and then inserts its own: two identical
	// requests at the same time make the second insert collide with the first.
	collided := func() bool { return logs.FilterMessage(failMsg).Len() > 0 }
	for round := 0; round < dupKeyMaxRounds && !collided(); round++ {
		codes, bodies := burst(dupKeyBurst, router, http.MethodPut, "/v1/citizen/"+dupKeyCPF+"/phone", body)
		for i, code := range codes {
			switch code {
			case http.StatusOK:
			case http.StatusInternalServerError:
				assert.JSONEq(t, fmt.Sprintf(`{"error":%q}`, failBody), bodies[i])
			default:
				t.Fatalf("status %d (body %s), want 200 or 500", code, bodies[i])
			}
			for _, secret := range dupKeyForbidden {
				assert.NotContains(t, bodies[i], secret, "response body")
			}
		}
	}
	require.True(t, collided(), "no request collided on the unique index in %d rounds of %d", dupKeyMaxRounds, dupKeyBurst)

	for _, entry := range logs.FilterMessage(failMsg).All() {
		fields := entry.ContextMap()
		assert.EqualValues(t, 11000, fields["mongo_error_code"])
		assert.Equal(t, indexName, fields["mongo_index"])
		assert.Contains(t, fields["error"], "duplicate key error (code 11000, index "+indexName+")")
	}
	for _, entry := range logs.FilterMessage("failed to create phone verification record").All() {
		assert.EqualValues(t, 11000, entry.ContextMap()["mongo_error_code"])
		assert.Equal(t, indexName, entry.ContextMap()["mongo_index"])
	}
	requireNoKeyValuesInTelemetry(t, logs, recorder, dupKeyForbidden)
}
