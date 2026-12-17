package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/middleware"
	"github.com/prefeitura-rio/app-rmi/internal/models"
	"github.com/prefeitura-rio/app-rmi/internal/services"
)

const (
	inspAgentCPF   = "52998224725"
	inspOtherCPF   = "11144477735"
	inspMissingCPF = "39053344705"
)

// heimdallStub answers GET /api/v1/users/me with the roles of each bearer token.
type heimdallStub struct {
	server *httptest.Server
	calls  atomic.Int64
	roles  map[string][]string
	status int // when non-zero, every answer is this status
}

func newHeimdallStub(t *testing.T) *heimdallStub {
	t.Helper()
	h := &heimdallStub{roles: map[string][]string{}}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.calls.Add(1)
		if h.status != 0 {
			w.WriteHeader(h.status)
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		out, _ := json.Marshal(map[string]interface{}{"id": 1, "cpf": inspAgentCPF, "roles": h.roles[token]})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}))
	t.Cleanup(h.server.Close)
	return h
}

func inspectionJWT(cpf string) string {
	claims, _ := json.Marshal(models.JWTClaims{PreferredUsername: cpf, AZP: "portal-interno"})
	return "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
}

// setupInspectionHandlersTest wires the real chain: AuthMiddleware, RequireMobilidadeInspector
// (against a stub Heimdall) and the inspection handlers.
func setupInspectionHandlersTest(t *testing.T) (router *gin.Engine, heimdall *heimdallStub, cleanup func()) {
	t.Helper()
	_, baseCleanup := setupMobilidadeHandlersTest(t)
	seedHandlerCatalog(t)
	services.VehicleInspectionServiceInstance = services.NewVehicleInspectionService(services.VehicleServiceInstance)

	seedHandlerCitizen(t, inspAgentCPF, "Agente Seop")
	seedHandlerCitizen(t, inspOtherCPF, "Outro Dono")
	// A collection of its own: other test packages share this MongoDB and the audit one.
	prevAuditCollection := config.AppConfig.AuditLogsCollection
	config.AppConfig.AuditLogsCollection = "test_audit_logs_inspection_handlers"
	_ = config.MongoDB.Collection(config.AppConfig.AuditLogsCollection).Drop(context.Background())

	heimdall = newHeimdallStub(t)
	prevURL := config.AppConfig.HeimdallBaseURL
	config.AppConfig.HeimdallBaseURL = heimdall.server.URL

	router = gin.New()
	group := router.Group("/v1/mobilidade/inspection")
	group.Use(middleware.AuthMiddleware(), middleware.RequireMobilidadeInspector())
	group.GET("/people/:cpf", GetInspectionPerson)
	group.GET("/vehicles", SearchInspectionVehiclesBySerial)

	return router, heimdall, func() {
		config.AppConfig.HeimdallBaseURL = prevURL
		services.VehicleInspectionServiceInstance = nil
		_ = config.MongoDB.Collection(config.AppConfig.AuditLogsCollection).Drop(context.Background())
		config.AppConfig.AuditLogsCollection = prevAuditCollection
		baseCleanup()
	}
}

func doInspection(router *gin.Engine, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func createHandlerVehicle(t *testing.T, ownerCPF, serial string) *models.VehicleDetail {
	t.Helper()
	brand, model := "brand_caloi", "model_e-vibe"
	has := false
	created, err := services.VehicleServiceInstance.CreateVehicle(context.Background(), ownerCPF, &models.VehicleCreateRequest{
		DisplayName:          "Bike",
		BrandID:              &brand,
		ModelID:              &model,
		Color:                "Preto",
		SerialNumber:         serial,
		SerialNumberPhotoURL: "https://storage.googleapis.com/s.jpg",
		VehiclePhotoURL:      "https://storage.googleapis.com/v.jpg",
		HasInvoice:           &has,
		SelfDeclaration:      true,
	})
	require.NoError(t, err)
	return created
}

// auditEvents returns the READ events of a resource, waiting briefly for the async writer.
func auditEvents(t *testing.T, resource string, want int) []bson.M {
	t.Helper()
	var docs []bson.M
	require.Eventually(t, func() bool {
		cur, err := config.MongoDB.Collection(config.AppConfig.AuditLogsCollection).Find(context.Background(), bson.M{"resource": resource})
		require.NoError(t, err)
		docs = nil
		require.NoError(t, cur.All(context.Background(), &docs))
		return len(docs) >= want
	}, 3*time.Second, 50*time.Millisecond, "audit events for %s", resource)
	return docs
}

func TestInspectionAuthorization_Matrix(t *testing.T) {
	router, heimdall, cleanup := setupInspectionHandlersTest(t)
	defer cleanup()
	createHandlerVehicle(t, handlerOwnerCPF, "SN-AUTH-1")

	agentToken := inspectionJWT(inspAgentCPF)
	ownerToken := inspectionJWT(handlerOwnerCPF) // owns the vehicle, has no role
	heimdall.roles[agentToken] = []string{"cadmicro:editor"}
	heimdall.roles[ownerToken] = []string{}

	for _, path := range []string{
		"/v1/mobilidade/inspection/people/" + handlerOwnerCPF,
		"/v1/mobilidade/inspection/vehicles?serial_number=SN-AUTH-1",
	} {
		assert.Equal(t, http.StatusUnauthorized, doInspection(router, path, "").Code, "no token: %s", path)
		assert.Equal(t, http.StatusOK, doInspection(router, path, agentToken).Code, "agent: %s", path)

		denied := doInspection(router, path, ownerToken)
		assert.Equal(t, http.StatusForbidden, denied.Code, "the owner of the vehicle has no inspection role: %s", path)
		assert.NotContains(t, denied.Body.String(), "SN-AUTH-1", "a denied call returns no data")
	}
}

func TestInspectionAuthorization_HeimdallDownFailsClosed(t *testing.T) {
	router, heimdall, cleanup := setupInspectionHandlersTest(t)
	defer cleanup()
	createHandlerVehicle(t, handlerOwnerCPF, "SN-DOWN-1")

	heimdall.status = http.StatusInternalServerError
	w := doInspection(router, "/v1/mobilidade/inspection/people/"+handlerOwnerCPF, inspectionJWT("00000000191"))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.NotContains(t, w.Body.String(), "SN-DOWN-1")
}

func TestGetInspectionPerson_OKAndAudited(t *testing.T) {
	router, heimdall, cleanup := setupInspectionHandlersTest(t)
	defer cleanup()
	created := createHandlerVehicle(t, handlerOwnerCPF, "SN-OK-0001")

	token := inspectionJWT(inspAgentCPF)
	heimdall.roles[token] = []string{"cadmicro:admin"}
	w := doInspection(router, "/v1/mobilidade/inspection/people/"+handlerOwnerCPF, token)
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var resp models.InspectionPersonResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, handlerOwnerCPF, resp.Person.CPF)
	assert.Equal(t, "Ana Owner", resp.Person.Name)
	require.Len(t, resp.Vehicles, 1)
	assert.Equal(t, created.ID.Hex(), resp.Vehicles[0].ID)
	assert.Equal(t, "SN-OK-0001", resp.Vehicles[0].SerialNumber)
	assert.Equal(t, models.VehicleRoleOwner, resp.Vehicles[0].Role)

	// Formatted CPF is accepted and normalized.
	formatted := doInspection(router, "/v1/mobilidade/inspection/people/"+"100.000.000-19", token)
	assert.Equal(t, http.StatusOK, formatted.Code)

	events := auditEvents(t, "mobilidade_inspection", 2)
	ev := events[0]
	assert.Equal(t, "READ", ev["action"])
	assert.Equal(t, handlerOwnerCPF, ev["cpf"], "the citizen whose data was read")
	assert.Equal(t, handlerOwnerCPF, ev["resource_id"])
	assert.Equal(t, inspAgentCPF, ev["user_id"], "the agent who read it")
	meta, _ := ev["metadata"].(bson.M)
	assert.Equal(t, "true", meta["found"])
	assert.Equal(t, "1", meta["vehicles"])
	assert.Equal(t, inspAgentCPF, meta["inspector_cpf"])
}

func TestGetInspectionPerson_BadAndMissing(t *testing.T) {
	router, heimdall, cleanup := setupInspectionHandlersTest(t)
	defer cleanup()
	token := inspectionJWT(inspAgentCPF)
	heimdall.roles[token] = []string{"admin"}

	for _, bad := range []string{"123", "11111111111", "12345678900", "abc"} {
		w := doInspection(router, "/v1/mobilidade/inspection/people/"+bad, token)
		assert.Equal(t, http.StatusBadRequest, w.Code, bad)
	}

	w := doInspection(router, "/v1/mobilidade/inspection/people/"+inspMissingCPF, token)
	assert.Equal(t, http.StatusNotFound, w.Code)
	events := auditEvents(t, "mobilidade_inspection", 1)
	meta, _ := events[0]["metadata"].(bson.M)
	assert.Equal(t, "false", meta["found"], "a lookup without result is audited too")
}

func TestSearchInspectionVehiclesBySerial(t *testing.T) {
	router, heimdall, cleanup := setupInspectionHandlersTest(t)
	defer cleanup()
	createHandlerVehicle(t, handlerOwnerCPF, "AB-123-XYZ")
	time.Sleep(5 * time.Millisecond)
	createHandlerVehicle(t, inspOtherCPF, "ab123xyz")

	token := inspectionJWT(inspAgentCPF)
	heimdall.roles[token] = []string{"cadmicro:editor"}

	w := doInspection(router, "/v1/mobilidade/inspection/vehicles?serial_number=ab-123-xyz", token)
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	var resp models.InspectionSerialResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "AB123XYZ", resp.SerialNumberNormalized)
	assert.Equal(t, models.InspectionAlertHigh, resp.Alert.Level)
	require.Len(t, resp.Records, 2)
	assert.True(t, resp.Records[0].FirstRegistered)
	assert.Equal(t, handlerOwnerCPF, resp.Records[0].Owner.CPF)

	// One audit event per owner shown, on the serial resource.
	events := auditEvents(t, "mobilidade_inspection_serial", 2)
	cpfs := map[string]bool{}
	for _, ev := range events {
		cpfs[ev["cpf"].(string)] = true
		assert.Equal(t, "READ", ev["action"])
		assert.Equal(t, "AB123XYZ", ev["resource_id"])
		assert.Equal(t, inspAgentCPF, ev["user_id"])
	}
	assert.True(t, cpfs[handlerOwnerCPF])
	assert.True(t, cpfs[inspOtherCPF])
}

func TestSearchInspectionVehiclesBySerial_NotRegisteredAndInvalid(t *testing.T) {
	router, heimdall, cleanup := setupInspectionHandlersTest(t)
	defer cleanup()
	token := inspectionJWT(inspAgentCPF)
	heimdall.roles[token] = []string{"cadmicro:editor"}

	w := doInspection(router, "/v1/mobilidade/inspection/vehicles?serial_number=NOPE-9999", token)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"records":[]`)
	assert.Contains(t, w.Body.String(), `"level":"none"`)
	events := auditEvents(t, "mobilidade_inspection_serial", 1)
	assert.Equal(t, inspAgentCPF, events[0]["cpf"], "without owners the event goes on the agent")

	for _, bad := range []string{"", "ab", "ab%20cd%20ef", "ab_1234"} {
		w := doInspection(router, "/v1/mobilidade/inspection/vehicles?serial_number="+bad, token)
		assert.Equal(t, http.StatusBadRequest, w.Code, "serial %q", bad)
	}
}
