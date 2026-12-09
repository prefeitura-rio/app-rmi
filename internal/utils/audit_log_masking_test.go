package utils

import (
	"context"
	"fmt"
	"testing"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// The audit events of the self-declared updates (phone, address, e-mail) use the CPF as resource id,
// and the success log of the event repeated it: the log must hold only the masked value.
func TestLogAuditEvent_SyncLogDoesNotHoldCPFAsResourceID(t *testing.T) {
	setupTestEnvironment()

	previousEnabled := config.AppConfig.AuditLogsEnabled
	previousWorker := auditWorker
	config.AppConfig.AuditLogsEnabled = true
	auditWorker = nil
	t.Cleanup(func() {
		config.AppConfig.AuditLogsEnabled = previousEnabled
		auditWorker = previousWorker
	})

	core, logs := observer.New(zapcore.DebugLevel)
	previousLogger := logging.Logger
	logging.Logger = logging.NewSafeLogger(zap.New(core))
	t.Cleanup(func() { logging.Logger = previousLogger })

	ctx := context.Background()
	collection := config.MongoDB.Collection(config.AppConfig.AuditLogsCollection)
	cleanup := func() {
		_, err := collection.DeleteMany(ctx, bson.M{"cpf": dupKeyCPF})
		require.NoError(t, err)
	}
	cleanup()
	t.Cleanup(cleanup)

	err := LogPhoneUpdate(ctx, AuditContext{CPF: dupKeyCPF, UserID: "user-dev1058"}, "none", dupKeyPhone)
	require.NoError(t, err)

	logged := logs.FilterMessage("audit event logged successfully").All()
	require.Len(t, logged, 1)
	assert.Equal(t, "***", logged[0].ContextMap()["resource_id"])
	for _, entry := range logs.All() {
		text := entry.Message + " " + fmt.Sprint(entry.ContextMap())
		assert.NotContains(t, text, dupKeyCPF, "log %q", entry.Message)
		assert.NotContains(t, text, dupKeyPhone, "log %q", entry.Message)
	}

	// The audit document itself keeps the CPF (traceability, by design).
	count, err := collection.CountDocuments(ctx, bson.M{"cpf": dupKeyCPF, "resource_id": dupKeyCPF})
	require.NoError(t, err)
	assert.EqualValues(t, 1, count)
}
