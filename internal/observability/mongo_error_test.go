package observability

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/mongo"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// Synthetic personal data: never a real citizen.
const (
	syntheticCPF   = "00000000191"
	syntheticPhone = "5521900000001"
)

func memoryDuplicateKeyError() error {
	return mongo.WriteException{WriteErrors: mongo.WriteErrors{{
		Code: 11000,
		Message: `E11000 duplicate key error collection: rmi_test.chat_memory index: phone_number_1_memory_name_1 ` +
			`dup key: { phone_number: "` + syntheticPhone + `", memory_name: "preferencias" }`,
	}}}
}

func verificationDuplicateKeyError() error {
	return mongo.WriteException{WriteErrors: mongo.WriteErrors{{
		Code: 11000,
		Message: `E11000 duplicate key error collection: rmi_test.phone_verifications index: cpf_1_phone_number_1 ` +
			`dup key: { cpf: "` + syntheticCPF + `", phone_number: "` + syntheticPhone + `" }`,
	}}}
}

func requireNoPersonalData(t *testing.T, text string) {
	t.Helper()
	for _, leaked := range []string{syntheticCPF, syntheticPhone, "preferencias", "dup key", "rmi_test", "phone_verifications", "chat_memory"} {
		assert.NotContains(t, text, leaked)
	}
}

func TestSafeMongoError_DuplicateKey(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantText  string
		wantIndex string
	}{
		{
			name:      "insert of a memory",
			err:       memoryDuplicateKeyError(),
			wantText:  "write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]",
			wantIndex: "phone_number_1_memory_name_1",
		},
		{
			name:      "insert of a phone verification",
			err:       verificationDuplicateKeyError(),
			wantText:  "write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]",
			wantIndex: "cpf_1_phone_number_1",
		},
		{
			name: "bulk write",
			err: mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{
				WriteError: mongo.WriteError{Code: 11000, Message: `E11000 duplicate key error collection: rmi_test.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "` + syntheticPhone + `", memory_name: "preferencias" }`},
			}}},
			wantText:  "bulk write exception: write errors: [duplicate key error (code 11000, index phone_number_1_memory_name_1)]",
			wantIndex: "phone_number_1_memory_name_1",
		},
		{
			name: "command error of an upsert",
			err: mongo.CommandError{Code: 11000, Name: "DuplicateKey", Message: `Plan executor error during findAndModify :: caused by :: ` +
				`E11000 duplicate key error collection: rmi_test.chat_memory index: phone_number_1_memory_name_1 dup key: { phone_number: "` + syntheticPhone + `", memory_name: "preferencias" }`},
			wantText:  "(DuplicateKey) Plan executor error during findAndModify :: caused by :: duplicate key error (code 11000, index phone_number_1_memory_name_1)",
			wantIndex: "phone_number_1_memory_name_1",
		},
		{
			name:      "wrapped by the caller keeps its context",
			err:       fmt.Errorf("failed to create verification record: %w", verificationDuplicateKeyError()),
			wantText:  "failed to create verification record: write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]",
			wantIndex: "cpf_1_phone_number_1",
		},
		{
			name:      "flattened to text by the caller",
			err:       fmt.Errorf("sync failed: %v", verificationDuplicateKeyError()),
			wantText:  "sync failed: write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]",
			wantIndex: "cpf_1_phone_number_1",
		},
		{
			name:     "reported by the driver as a duplicate key, but the text is not readable",
			err:      mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 11000, Message: `collision on ` + syntheticCPF}}},
			wantText: "duplicate key error (code 11000)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			safe := SafeMongoError(tt.err)
			require.Error(t, safe)

			assert.Equal(t, tt.wantText, safe.Error())
			requireNoPersonalData(t, safe.Error())
			requireNoPersonalData(t, fmt.Sprintf("%v|%+v|%s|%#v", safe, safe, safe, safe.Error()))

			var dup *MongoDuplicateKeyError
			require.True(t, errors.As(safe, &dup))
			assert.Equal(t, 11000, dup.Code)
			assert.Equal(t, tt.wantIndex, dup.Index)

			// The callers keep deciding by the type of the original error.
			if mongo.IsDuplicateKeyError(tt.err) {
				assert.True(t, mongo.IsDuplicateKeyError(safe), "mongo.IsDuplicateKeyError must keep working")
			}
			// Applying it again changes nothing.
			assert.Same(t, safe, SafeMongoError(safe))
		})
	}
}

func TestSafeMongoError_OtherErrorsAreUnchanged(t *testing.T) {
	assert.NoError(t, SafeMongoError(nil))

	for _, err := range []error{
		errors.New("connection refused"),
		mongo.ErrNoDocuments,
		fmt.Errorf("find failed: %w", mongo.ErrNoDocuments),
		mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 121, Message: "Document failed validation"}}},
	} {
		assert.Equal(t, err, SafeMongoError(err), err.Error())
	}
}

func TestSafeMongoError_WrappingAfterwardsStaysSafe(t *testing.T) {
	safe := SafeMongoError(verificationDuplicateKeyError())
	wrapped := fmt.Errorf("start phone verification: %w", safe)

	assert.Equal(t, wrapped, SafeMongoError(wrapped))
	requireNoPersonalData(t, wrapped.Error())
	assert.True(t, mongo.IsDuplicateKeyError(wrapped))
}

func TestMongoErrorField_DuplicateKey(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	logger.Error("failed to create phone verification record",
		CPFField(syntheticCPF),
		PhoneField(syntheticPhone),
		MongoErrorField(fmt.Errorf("failed to create verification record: %w", verificationDuplicateKeyError())))

	entries := logs.All()
	require.Len(t, entries, 1)
	fields := entries[0].ContextMap()

	assert.Equal(t, "failed to create verification record: write exception: write errors: [duplicate key error (code 11000, index cpf_1_phone_number_1)]", fields["error"])
	assert.EqualValues(t, 11000, fields["mongo_error_code"])
	assert.Equal(t, "cpf_1_phone_number_1", fields["mongo_index"])
	// The masked helpers are still the only form of the CPF and the phone.
	assert.Equal(t, MaskCPF(syntheticCPF), fields["cpf"])
	assert.Equal(t, MaskPhone(syntheticPhone), fields["phone_number"])

	for key, value := range fields {
		requireNoPersonalData(t, fmt.Sprint(key, "=", value))
	}
}

func TestMongoErrorField_OtherErrors(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	logger.Warn("find failed", MongoErrorField(errors.New("connection refused")))
	logger.Warn("no error", MongoErrorField(nil))

	entries := logs.All()
	require.Len(t, entries, 2)
	assert.Equal(t, map[string]interface{}{"error": "connection refused"}, entries[0].ContextMap())
	assert.Empty(t, entries[1].ContextMap())
}

func TestMongoErrorField_InWith(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core).With(MongoErrorField(memoryDuplicateKeyError()))

	logger.Warn("duplicate memory name for phone number", PhoneField(syntheticPhone))

	entries := logs.All()
	require.Len(t, entries, 1)
	fields := entries[0].ContextMap()
	assert.Equal(t, "phone_number_1_memory_name_1", fields["mongo_index"])
	for key, value := range fields {
		requireNoPersonalData(t, fmt.Sprint(key, "=", value))
	}
}
