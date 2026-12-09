package utils

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// DEV-1058: a MongoDB duplicate key error (E11000) repeats the values of the unique index, which
// are the CPF and the phone of the citizen on the verification collection.

// Synthetic personal data (never real). `go test ./...` runs the packages at the same time against
// the same database, and the handlers tests of DEV-1058 write and delete documents of their own CPF
// and phone, so these values are different from theirs.
const (
	dupKeyCPF   = "00000020036"
	dupKeyDDI   = "55"
	dupKeyDDD   = "21"
	dupKeyValor = "900000002"
	dupKeyPhone = dupKeyDDI + dupKeyDDD + dupKeyValor
)

var dupKeyForbidden = []string{dupKeyCPF, dupKeyPhone, dupKeyValor, "dup key", "E11000", "duplicate key error collection"}

func TestCreatePhoneVerification_DuplicateKey_ErrorAndLogHaveNoKeyValues(t *testing.T) {
	setupTestEnvironment()
	ctx := context.Background()
	collection := config.MongoDB.Collection(config.AppConfig.PhoneVerificationCollection)

	_, err := collection.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "cpf", Value: 1}, {Key: "phone_number", Value: 1}},
		Options: options.Index().SetName("cpf_1_phone_number_1").SetUnique(true),
	})
	require.NoError(t, err)
	cleanup := func() {
		_, err := collection.DeleteMany(ctx, bson.M{"cpf": dupKeyCPF})
		require.NoError(t, err)
	}
	cleanup()
	t.Cleanup(cleanup)

	core, logs := observer.New(zapcore.DebugLevel)
	previous := logging.Logger
	logging.Logger = logging.NewSafeLogger(zap.New(core))
	t.Cleanup(func() { logging.Logger = previous })

	data := PhoneVerificationData{
		CPF:         dupKeyCPF,
		DDI:         dupKeyDDI,
		DDD:         dupKeyDDD,
		Valor:       dupKeyValor,
		PhoneNumber: dupKeyPhone,
		Code:        "000000",
		ExpiresAt:   time.Now().Add(time.Minute),
	}
	require.NoError(t, CreatePhoneVerification(ctx, data))

	err = CreatePhoneVerification(ctx, data)
	require.Error(t, err)

	// The caller can still tell it is a duplicate key...
	assert.True(t, mongo.IsDuplicateKeyError(err))
	// ...but the text it can log, record or answer has only the code and the index.
	assert.Equal(t, "failed to create verification record: write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]", err.Error())

	failures := logs.FilterMessage("failed to create phone verification record").All()
	require.Len(t, failures, 1)
	fields := failures[0].ContextMap()
	assert.EqualValues(t, 11000, fields["mongo_error_code"])
	assert.Equal(t, "cpf_1_phone_number_1", fields["mongo_index"])
	for _, entry := range logs.All() {
		text := entry.Message + " " + fmt.Sprint(entry.ContextMap())
		for _, secret := range dupKeyForbidden {
			assert.NotContains(t, text, secret, "log %q", entry.Message)
		}
	}

	// The same error goes to a span (as the handlers do) without the key values either.
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	_, span := provider.Tracer("dev-1058").Start(ctx, "create")
	RecordErrorInSpan(span, err, map[string]interface{}{"db.operation": "create"})
	span.End()
	requireSpanWithoutKeyValues(t, recorder)
}

// RecordErrorInSpan is the net under every span: an error that still has the raw driver text
// (not sanitised at its source) is recorded without the key values.
func TestRecordErrorInSpan_DuplicateKeyDropsKeyValues(t *testing.T) {
	raw := mongo.WriteException{WriteErrors: mongo.WriteErrors{{
		Code: 11000,
		Message: `E11000 duplicate key error collection: rmi_test.phone_verifications index: cpf_1_phone_number_1 ` +
			`dup key: { cpf: "` + dupKeyCPF + `", phone_number: "` + dupKeyPhone + `" }`,
	}}}

	for name, err := range map[string]error{
		"driver error":  raw,
		"wrapped error": fmt.Errorf("failed to create verification record: %w", raw),
	} {
		t.Run(name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			defer func() { _ = provider.Shutdown(context.Background()) }()

			_, span := provider.Tracer("dev-1058").Start(context.Background(), "create")
			RecordErrorInSpan(span, err, map[string]interface{}{"db.operation": "create"})
			span.End()

			requireSpanWithoutKeyValues(t, recorder)

			ended := recorder.Ended()
			require.Len(t, ended, 1)
			require.Len(t, ended[0].Events(), 1)
			var message string
			for _, kv := range ended[0].Events()[0].Attributes {
				if string(kv.Key) == "exception.message" {
					message = kv.Value.AsString()
				}
			}
			assert.Contains(t, message, "duplicate key error (code 11000, index cpf_1_phone_number_1)")
		})
	}
}

func TestRecordErrorInSpan_OtherErrorsKeepTheirText(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer func() { _ = provider.Shutdown(context.Background()) }()

	_, span := provider.Tracer("dev-1058").Start(context.Background(), "find")
	RecordErrorInSpan(span, errors.New("connection refused"), nil)
	span.End()

	ended := recorder.Ended()
	require.Len(t, ended, 1)
	require.Len(t, ended[0].Events(), 1)
	var message string
	for _, kv := range ended[0].Events()[0].Attributes {
		if string(kv.Key) == "exception.message" {
			message = kv.Value.AsString()
		}
	}
	assert.Equal(t, "connection refused", message)
}

func requireSpanWithoutKeyValues(t *testing.T, recorder *tracetest.SpanRecorder) {
	t.Helper()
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
		for _, secret := range dupKeyForbidden {
			assert.NotContains(t, text, secret, "span %q", span.Name())
		}
	}
}

// The generic write helpers take any collection, so their errors are the safe ones: a unique index
// on a CPF or phone puts the values in the driver text.
func TestWriteHelpers_DuplicateKeyErrorHasNoKeyValues(t *testing.T) {
	setupTestEnvironment()
	ctx := context.Background()
	collection := config.MongoDB.Collection("dev1058_unique_helpers")
	require.NoError(t, collection.Drop(ctx))
	t.Cleanup(func() { _ = collection.Drop(ctx) })

	_, err := collection.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "cpf", Value: 1}, {Key: "phone_number", Value: 1}},
		Options: options.Index().SetName("cpf_1_phone_number_1").SetUnique(true),
	})
	require.NoError(t, err)
	_, err = collection.InsertOne(ctx, bson.M{"cpf": dupKeyCPF, "phone_number": dupKeyPhone})
	require.NoError(t, err)
	_, err = collection.InsertOne(ctx, bson.M{"cpf": "00000000000", "phone_number": "5500000000000"})
	require.NoError(t, err)

	// The server wording before the E11000 depends on its version (MongoDB 8 adds "Plan executor error
	// during update :: caused by ::" to updates), so only the insert has an exact expectation.
	const wantInsertText = "write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]"
	clash := bson.M{"$set": bson.M{"cpf": dupKeyCPF, "phone_number": dupKeyPhone}}
	other := bson.M{"cpf": "00000000000"}

	tests := map[string]func() error{
		"InsertOneWithTimeout": func() error {
			_, err := InsertOneWithTimeout(ctx, collection, bson.M{"cpf": dupKeyCPF, "phone_number": dupKeyPhone}, time.Second)
			return err
		},
		"UpdateOneWithTimeout": func() error {
			_, err := UpdateOneWithTimeout(ctx, collection, other, clash, time.Second)
			return err
		},
		"UpsertOneWithTimeout": func() error {
			_, err := UpsertOneWithTimeout(ctx, collection, bson.M{"cpf": "00000000001"}, clash, time.Second)
			return err
		},
		"BulkWriteWithWriteConcern": func() error {
			_, err := BulkWriteWithWriteConcern(ctx, collection.Name(), []mongo.WriteModel{
				mongo.NewInsertOneModel().SetDocument(bson.M{"cpf": dupKeyCPF, "phone_number": dupKeyPhone}),
			}, "test")
			return err
		},
		"ExecuteBulkWriteOptimized": func() error {
			_, err := ExecuteBulkWriteOptimized(ctx, collection.Name(), []mongo.WriteModel{
				mongo.NewInsertOneModel().SetDocument(bson.M{"cpf": dupKeyCPF, "phone_number": dupKeyPhone}),
			}, "test")
			return err
		},
	}

	for name, run := range tests {
		t.Run(name, func(t *testing.T) {
			err := run()
			require.Error(t, err)
			assert.True(t, mongo.IsDuplicateKeyError(err), "callers still tell a duplicate key apart")
			for _, secret := range dupKeyForbidden {
				assert.NotContains(t, err.Error(), secret)
			}
			assert.Contains(t, err.Error(), "duplicate key error (code 11000, index cpf_1_phone_number_1)")
			if name == "InsertOneWithTimeout" {
				assert.Equal(t, wantInsertText, err.Error())
			}
			if name == "UpdateOneWithTimeout" || name == "UpsertOneWithTimeout" {
				assert.True(t, strings.HasPrefix(err.Error(), "write exception: write errors: ["), err.Error())
				assert.True(t, strings.HasSuffix(err.Error(), "]"), err.Error())
			}
		})
	}
}
