package services

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/models"
)

const (
	inspectionThirdCPF  = "52998224725"
	inspectionFourthCPF = "39053344705"
)

func TestComputeSerialAlert(t *testing.T) {
	rec := func(owner, brand string, active bool) serialRecord {
		return serialRecord{OwnerCPF: owner, BrandKey: brand, Active: active}
	}
	tests := []struct {
		name       string
		records    []serialRecord
		wantLevel  models.InspectionSerialAlertLevel
		wantActive int
		wantOwners int
	}{
		{"single active registration", []serialRecord{rec("a", "brand_caloi", true)}, models.InspectionAlertNone, 1, 1},
		{"no registrations", nil, models.InspectionAlertNone, 0, 0},
		{"two owners, same brand", []serialRecord{rec("a", "brand_caloi", true), rec("b", "brand_caloi", true)}, models.InspectionAlertHigh, 2, 2},
		{"two owners, brand unknown on both", []serialRecord{rec("a", "", true), rec("b", "", true)}, models.InspectionAlertHigh, 2, 2},
		{"two owners, one catalog brand and one Outro", []serialRecord{rec("a", "brand_caloi", true), rec("b", "", true)}, models.InspectionAlertHigh, 2, 2},
		{"two owners, different catalog brands", []serialRecord{rec("a", "brand_caloi", true), rec("b", "brand_x", true)}, models.InspectionAlertMedium, 2, 2},
		{"three owners, two brands", []serialRecord{rec("a", "brand_caloi", true), rec("b", "brand_caloi", true), rec("c", "brand_x", true)}, models.InspectionAlertMedium, 3, 3},
		{"same owner twice", []serialRecord{rec("a", "brand_caloi", true), rec("a", "brand_caloi", true)}, models.InspectionAlertInfo, 2, 1},
		{"history under another owner", []serialRecord{rec("a", "brand_caloi", true), rec("b", "brand_caloi", false)}, models.InspectionAlertInfo, 1, 1},
		{"history under the same owner (re-registered)", []serialRecord{rec("a", "brand_caloi", true), rec("a", "brand_caloi", false)}, models.InspectionAlertNone, 1, 1},
		{"only deleted registrations", []serialRecord{rec("a", "brand_caloi", false)}, models.InspectionAlertInfo, 0, 0},
		{"deleted registrations do not make a high alert", []serialRecord{rec("a", "brand_caloi", true), rec("b", "brand_caloi", false), rec("c", "brand_caloi", false)}, models.InspectionAlertInfo, 1, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := computeSerialAlert(tt.records)
			assert.Equal(t, tt.wantLevel, got.Level)
			assert.Equal(t, tt.wantActive, got.ActiveRecords)
			assert.Equal(t, tt.wantOwners, got.DistinctOwners)
		})
	}
}

func TestIsLowConfidenceSerial(t *testing.T) {
	assert.True(t, isLowConfidenceSerial("0000", 1), "one repeated character")
	assert.True(t, isLowConfidenceSerial("AAAAAA", 1))
	assert.True(t, isLowConfidenceSerial("AB123", 6), "shared by more than 5 active registrations")
	assert.False(t, isLowConfidenceSerial("AB123", 5))
	assert.False(t, isLowConfidenceSerial("1234", 2))
	assert.False(t, isLowConfidenceSerial("AB123", 1))
}

func TestMergeConductorContact(t *testing.T) {
	link := models.VehicleConductor{ConductorCPF: "c", ConductorName: "Snapshot", NotifyEmail: "snap@x.com", Phone: "111"}
	got := mergeConductorContact(link, models.InspectionContact{Name: "Live", Email: ""})
	assert.Equal(t, models.InspectionContact{CPF: "c", Name: "Live", Phone: "111", Email: "snap@x.com"}, got)
}

// setupInspectionTest prepares the mobilidade test collections with the catalog, the indexes
// the inspection reads rely on, and four citizens.
func setupInspectionTest(t *testing.T) (*VehicleService, *VehicleConductorService, *VehicleInspectionService, func()) {
	t.Helper()
	vehicleSvc, conductorSvc, _, cleanup := setupMobilidadeVehicleServiceTest(t)
	seedMobilidadeCatalog(t)

	ctx := context.Background()
	_, err := config.MongoDB.Collection(config.AppConfig.MobilidadeBrandCollection).InsertOne(ctx,
		bson.M{"_id": "brand_x", "name": "Xbike", "is_other": false})
	require.NoError(t, err)
	_, err = config.MongoDB.Collection(config.AppConfig.MobilidadeModelCollection).InsertOne(ctx,
		bson.M{"_id": "model_x1", "brand_id": "brand_x", "name": "X1", "vehicle_type": "bicicleta_eletrica", "is_other": false})
	require.NoError(t, err)

	createInspectionIndexes(t)
	seedMobilidadeCitizen(t, inspectionThirdCPF, "Carla Terceira")
	seedMobilidadeCitizen(t, inspectionFourthCPF, "Davi Quarto")
	return vehicleSvc, conductorSvc, NewVehicleInspectionService(vehicleSvc), cleanup
}

// createInspectionIndexes mirrors the indexes of config.ensureMobilidade* on the test collections.
func createInspectionIndexes(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	vehicles := config.MongoDB.Collection(config.AppConfig.MobilidadeVehicleCollection)
	conductors := config.MongoDB.Collection(config.AppConfig.MobilidadeConductorCollection)
	_, err := vehicles.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{
			Keys: bson.D{{Key: "owner_cpf", Value: 1}},
			Options: options.Index().SetName("idx_mobilidade_vehicles_owner_active").
				SetPartialFilterExpression(bson.M{"deleted_at": nil}),
		},
		{
			Keys:    bson.D{{Key: "serial_number_normalized", Value: 1}, {Key: "created_at", Value: 1}},
			Options: options.Index().SetName("idx_mobilidade_vehicles_serial_normalized"),
		},
	})
	require.NoError(t, err)
	_, err = conductors.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "conductor_cpf", Value: 1}, {Key: "status", Value: 1}},
			Options: options.Index().SetName("idx_mobilidade_conductors_cpf_status"),
		},
		{
			Keys:    bson.D{{Key: "vehicle_id", Value: 1}, {Key: "status", Value: 1}},
			Options: options.Index().SetName("idx_mobilidade_conductors_vehicle_status"),
		},
	})
	require.NoError(t, err)
}

func inspectionRequest(serial string) *models.VehicleCreateRequest {
	req := catalogCreateRequest()
	req.SerialNumber = serial
	return req
}

func inspectionRequestBrandX(serial string) *models.VehicleCreateRequest {
	req := inspectionRequest(serial)
	brand, model := "brand_x", "model_x1"
	req.BrandID, req.ModelID = &brand, &model
	return req
}

func mustCreate(t *testing.T, svc *VehicleService, cpf string, req *models.VehicleCreateRequest) *models.VehicleDetail {
	t.Helper()
	created, err := svc.CreateVehicle(context.Background(), cpf, req)
	require.NoError(t, err)
	return created
}

func acceptConductor(t *testing.T, cs *VehicleConductorService, ownerCPF, vehicleID, conductorCPF, email string) *models.VehicleConductor {
	t.Helper()
	ctx := context.Background()
	link, err := cs.InviteConductor(ctx, ownerCPF, vehicleID, &models.InviteConductorRequest{CPF: conductorCPF, Email: email})
	require.NoError(t, err)
	_, err = cs.RespondInvitation(ctx, conductorCPF, link.ID.Hex(), &models.RespondInvitationRequest{Status: models.InvitationResponseAccepted})
	require.NoError(t, err)
	return link
}

func TestInspection_GetPerson_OwnerWithConductors(t *testing.T) {
	vehicleSvc, conductorSvc, svc, cleanup := setupInspectionTest(t)
	defer cleanup()
	ctx := context.Background()

	v1 := mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("SN-ABC-123456"))
	time.Sleep(5 * time.Millisecond)
	v2 := mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, otherCreateRequest())

	// v1: one accepted conductor, one pending invite, one revoked.
	acceptConductor(t, conductorSvc, mobilidadeOwnerCPF, v1.ID.Hex(), mobilidadeConductorCPF, "joao@example.com")
	_, err := conductorSvc.InviteConductor(ctx, mobilidadeOwnerCPF, v1.ID.Hex(), &models.InviteConductorRequest{CPF: inspectionThirdCPF, Email: "carla@example.com"})
	require.NoError(t, err)
	revoked := acceptConductor(t, conductorSvc, mobilidadeOwnerCPF, v1.ID.Hex(), inspectionFourthCPF, "davi@example.com")
	require.NoError(t, conductorSvc.RemoveConductor(ctx, mobilidadeOwnerCPF, v1.ID.Hex(), revoked.ID.Hex()))

	got, err := svc.GetPerson(ctx, mobilidadeOwnerCPF)
	require.NoError(t, err)

	assert.Equal(t, mobilidadeOwnerCPF, got.Person.CPF)
	assert.Equal(t, "Ana Souza", got.Person.Name)
	assert.Equal(t, "ana@example.com", got.Person.Email)

	require.Len(t, got.Vehicles, 2)
	assert.Equal(t, v2.ID.Hex(), got.Vehicles[0].ID, "most recent first")
	assert.Equal(t, v1.ID.Hex(), got.Vehicles[1].ID)

	free := got.Vehicles[0]
	assert.Equal(t, models.VehicleRoleOwner, free.Role)
	assert.Equal(t, "Xiaomi", free.BrandName, "free text wins over the catalog")
	assert.Equal(t, "Mi Electric Scooter 4", free.ModelName)
	assert.Empty(t, free.Conductors)
	assert.Nil(t, free.Owner)
	assert.Nil(t, free.InvoicePhotoURL)
	assert.False(t, free.HasInvoice)

	cat := got.Vehicles[1]
	assert.Equal(t, "Caloi", cat.BrandName)
	assert.Equal(t, "E-Vibe", cat.ModelName)
	assert.Equal(t, "SN-ABC-123456", cat.SerialNumber)
	assert.Equal(t, v1.RegistrationNumber, cat.RegistrationNumber)
	assert.Equal(t, "https://storage.googleapis.com/serial.jpg", cat.SerialNumberPhotoURL)
	require.NotNil(t, cat.InvoicePhotoURL)
	require.Len(t, cat.Conductors, 1, "only accepted conductors")
	assert.Equal(t, mobilidadeConductorCPF, cat.Conductors[0].CPF)
	assert.Equal(t, "João Condutor", cat.Conductors[0].Name)
	assert.Equal(t, "joao@example.com", cat.Conductors[0].Email)
	assert.Equal(t, models.InspectionAlertNone, cat.SerialAlert.Level)
	assert.Equal(t, 1, cat.SerialAlert.ActiveRecords)
}

func TestInspection_GetPerson_ConductorSeesOwner(t *testing.T) {
	vehicleSvc, conductorSvc, svc, cleanup := setupInspectionTest(t)
	defer cleanup()
	ctx := context.Background()

	shared := mustCreate(t, vehicleSvc, mobilidadeOtherCPF, inspectionRequest("SN-SHARED-1"))
	acceptConductor(t, conductorSvc, mobilidadeOtherCPF, shared.ID.Hex(), mobilidadeConductorCPF, "joao@example.com")
	// A pending invite to another vehicle does not count.
	pendingOnly := mustCreate(t, vehicleSvc, mobilidadeOtherCPF, otherCreateRequest())
	_, err := conductorSvc.InviteConductor(ctx, mobilidadeOtherCPF, pendingOnly.ID.Hex(), &models.InviteConductorRequest{CPF: mobilidadeConductorCPF, Email: "joao@example.com"})
	require.NoError(t, err)

	got, err := svc.GetPerson(ctx, mobilidadeConductorCPF)
	require.NoError(t, err)
	assert.Equal(t, "João Condutor", got.Person.Name)
	require.Len(t, got.Vehicles, 1)
	v := got.Vehicles[0]
	assert.Equal(t, shared.ID.Hex(), v.ID)
	assert.Equal(t, models.VehicleRoleConductor, v.Role)
	require.NotNil(t, v.Owner)
	assert.Equal(t, mobilidadeOtherCPF, v.Owner.CPF)
	assert.Equal(t, "Outro Owner", v.Owner.Name)
	assert.NotNil(t, v.Conductors)
	assert.Empty(t, v.Conductors, "a conductor does not see the other conductors")
}

func TestInspection_GetPerson_OwnerAndConductorAtTheSameTime(t *testing.T) {
	vehicleSvc, conductorSvc, svc, cleanup := setupInspectionTest(t)
	defer cleanup()

	own := mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("SN-OWN-0001"))
	time.Sleep(5 * time.Millisecond)
	shared := mustCreate(t, vehicleSvc, mobilidadeOtherCPF, otherCreateRequest())
	acceptConductor(t, conductorSvc, mobilidadeOtherCPF, shared.ID.Hex(), mobilidadeOwnerCPF, "ana@example.com")

	got, err := svc.GetPerson(context.Background(), mobilidadeOwnerCPF)
	require.NoError(t, err)
	require.Len(t, got.Vehicles, 2)
	roles := map[string]models.VehicleRole{}
	for _, v := range got.Vehicles {
		roles[v.ID] = v.Role
	}
	assert.Equal(t, models.VehicleRoleOwner, roles[own.ID.Hex()])
	assert.Equal(t, models.VehicleRoleConductor, roles[shared.ID.Hex()])
}

func TestInspection_GetPerson_NotFound(t *testing.T) {
	vehicleSvc, conductorSvc, svc, cleanup := setupInspectionTest(t)
	defer cleanup()
	ctx := context.Background()

	// No vehicle at all.
	_, err := svc.GetPerson(ctx, inspectionFourthCPF)
	assert.ErrorIs(t, err, ErrInspectionPersonNotFound)

	// Only a pending / rejected / revoked link, and a deleted vehicle.
	v := mustCreate(t, vehicleSvc, mobilidadeOtherCPF, inspectionRequest("SN-GONE-0001"))
	_, err = conductorSvc.InviteConductor(ctx, mobilidadeOtherCPF, v.ID.Hex(), &models.InviteConductorRequest{CPF: inspectionFourthCPF, Email: "davi@example.com"})
	require.NoError(t, err)
	_, err = svc.GetPerson(ctx, inspectionFourthCPF)
	assert.ErrorIs(t, err, ErrInspectionPersonNotFound, "a pending invite is not a link")

	gone := mustCreate(t, vehicleSvc, inspectionThirdCPF, otherCreateRequest())
	require.NoError(t, vehicleSvc.DeleteVehicle(ctx, inspectionThirdCPF, gone.ID.Hex()))
	_, err = svc.GetPerson(ctx, inspectionThirdCPF)
	assert.ErrorIs(t, err, ErrInspectionPersonNotFound, "a deleted vehicle does not count")
}

func TestInspection_GetPerson_SerialAlert(t *testing.T) {
	vehicleSvc, _, svc, cleanup := setupInspectionTest(t)
	defer cleanup()
	ctx := context.Background()

	mine := mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("ab-123-xyz"))
	time.Sleep(5 * time.Millisecond)
	mustCreate(t, vehicleSvc, mobilidadeOtherCPF, inspectionRequest("AB123XYZ"))

	got, err := svc.GetPerson(ctx, mobilidadeOwnerCPF)
	require.NoError(t, err)
	require.Len(t, got.Vehicles, 1)
	assert.Equal(t, mine.ID.Hex(), got.Vehicles[0].ID)
	assert.Equal(t, models.InspectionAlertHigh, got.Vehicles[0].SerialAlert.Level, "formatting differences are the same serial number")
	assert.Equal(t, 2, got.Vehicles[0].SerialAlert.ActiveRecords)

	// The other owner sees the alert too.
	other, err := svc.GetPerson(ctx, mobilidadeOtherCPF)
	require.NoError(t, err)
	assert.Equal(t, models.InspectionAlertHigh, other.Vehicles[0].SerialAlert.Level)
}

func TestInspection_SearchBySerial_High(t *testing.T) {
	vehicleSvc, conductorSvc, svc, cleanup := setupInspectionTest(t)
	defer cleanup()
	ctx := context.Background()

	first := mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("AB-123-XYZ"))
	time.Sleep(5 * time.Millisecond)
	second := mustCreate(t, vehicleSvc, mobilidadeOtherCPF, inspectionRequest("ab123xyz"))
	acceptConductor(t, conductorSvc, mobilidadeOwnerCPF, first.ID.Hex(), mobilidadeConductorCPF, "joao@example.com")
	// A third, deleted registration of another person is history.
	time.Sleep(5 * time.Millisecond)
	old := mustCreate(t, vehicleSvc, inspectionThirdCPF, inspectionRequest("AB-123-XYZ"))
	require.NoError(t, vehicleSvc.DeleteVehicle(ctx, inspectionThirdCPF, old.ID.Hex()))

	got, err := svc.SearchBySerial(ctx, "  ab-123-xyz ")
	require.NoError(t, err)

	assert.Equal(t, "AB123XYZ", got.SerialNumberNormalized)
	assert.Equal(t, models.InspectionAlertHigh, got.Alert.Level)
	assert.Equal(t, 2, got.Alert.ActiveRecords)
	assert.Equal(t, 2, got.Alert.DistinctOwners)
	assert.False(t, got.Alert.LowConfidence)
	assert.False(t, got.Truncated)

	require.Len(t, got.Records, 2)
	assert.Equal(t, first.ID.Hex(), got.Records[0].VehicleID, "oldest first")
	assert.True(t, got.Records[0].FirstRegistered)
	assert.False(t, got.Records[1].FirstRegistered)
	assert.Equal(t, second.ID.Hex(), got.Records[1].VehicleID)
	assert.Equal(t, "AB-123-XYZ", got.Records[0].SerialNumber, "the serial as typed")
	assert.Equal(t, mobilidadeOwnerCPF, got.Records[0].Owner.CPF)
	assert.Equal(t, "Ana Souza", got.Records[0].Owner.Name)
	assert.Equal(t, "ana@example.com", got.Records[0].Owner.Email)
	assert.Equal(t, 1, got.Records[0].ConductorsCount)
	assert.Equal(t, 0, got.Records[1].ConductorsCount)
	assert.Equal(t, "Caloi", got.Records[0].BrandName)

	require.Len(t, got.PreviousRecords, 1)
	prev := got.PreviousRecords[0]
	assert.Equal(t, inspectionThirdCPF, prev.Owner.CPF)
	assert.Equal(t, "Carla Terceira", prev.Owner.Name)
	assert.Empty(t, prev.Owner.Email, "the history shows who owned it, not how to reach them")
	assert.Empty(t, prev.Owner.Phone)
	require.NotNil(t, prev.DeletedAt)
}

func TestInspection_SearchBySerial_MediumAndInfo(t *testing.T) {
	vehicleSvc, _, svc, cleanup := setupInspectionTest(t)
	defer cleanup()
	ctx := context.Background()

	// Different catalog brands -> medium.
	mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("MED-0001"))
	mustCreate(t, vehicleSvc, mobilidadeOtherCPF, inspectionRequestBrandX("MED-0001"))
	got, err := svc.SearchBySerial(ctx, "MED-0001")
	require.NoError(t, err)
	assert.Equal(t, models.InspectionAlertMedium, got.Alert.Level)

	// Same owner twice -> info.
	mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("INFO-0001"))
	mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("INFO-0001"))
	got, err = svc.SearchBySerial(ctx, "info0001")
	require.NoError(t, err)
	assert.Equal(t, models.InspectionAlertInfo, got.Alert.Level)
	assert.Equal(t, 2, got.Alert.ActiveRecords)
	assert.Equal(t, 1, got.Alert.DistinctOwners)

	// Registered once, but with history under another owner -> info.
	old := mustCreate(t, vehicleSvc, inspectionThirdCPF, inspectionRequest("HIST-0001"))
	require.NoError(t, vehicleSvc.DeleteVehicle(ctx, inspectionThirdCPF, old.ID.Hex()))
	time.Sleep(5 * time.Millisecond)
	mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("HIST-0001"))
	got, err = svc.SearchBySerial(ctx, "HIST-0001")
	require.NoError(t, err)
	assert.Equal(t, models.InspectionAlertInfo, got.Alert.Level)
	require.Len(t, got.Records, 1)
	assert.False(t, got.Records[0].FirstRegistered, "only marked when there is more than one active registration")
	require.Len(t, got.PreviousRecords, 1)
}

func TestInspection_SearchBySerial_NoAlertAndNotRegistered(t *testing.T) {
	vehicleSvc, _, svc, cleanup := setupInspectionTest(t)
	defer cleanup()
	ctx := context.Background()

	mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("UNIQ-0001"))
	got, err := svc.SearchBySerial(ctx, "UNIQ-0001")
	require.NoError(t, err)
	assert.Equal(t, models.InspectionAlertNone, got.Alert.Level)
	require.Len(t, got.Records, 1)

	empty, err := svc.SearchBySerial(ctx, "NOPE-9999")
	require.NoError(t, err, "an unregistered serial number is an answer, not an error")
	assert.Equal(t, models.InspectionAlertNone, empty.Alert.Level)
	assert.NotNil(t, empty.Records)
	assert.Empty(t, empty.Records)
	assert.NotNil(t, empty.PreviousRecords)
	assert.Empty(t, empty.PreviousRecords)

	raw, err := json.Marshal(empty)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"records":[]`)
	assert.Contains(t, string(raw), `"previous_records":[]`)
}

// insertRawVehicles writes n active vehicles straight into the collection (no contact
// reads, no registration counter), for volume tests. Each gets the serial from serialFor(i).
func insertRawVehicles(t *testing.T, n int, ownerCPF string, serialFor func(i int) string) {
	t.Helper()
	brand, model := "brand_caloi", "model_e-vibe"
	docs := make([]interface{}, 0, n)
	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < n; i++ {
		serial := serialFor(i)
		docs = append(docs, models.Vehicle{
			ID:                     primitive.NewObjectID(),
			OwnerCPF:               ownerCPF,
			DisplayName:            "raw",
			BrandID:                &brand,
			ModelID:                &model,
			VehicleType:            models.VehicleTypeBicicletaEletrica,
			Color:                  "Preto",
			SerialNumber:           serial,
			SerialNumberNormalized: models.NormalizeVehicleSerialNumber(serial),
			RegistrationNumber:     "RJ-E-RAW" + primitive.NewObjectID().Hex(),
			CreatedAt:              base.Add(time.Duration(i) * time.Millisecond),
			UpdatedAt:              base,
		})
	}
	_, err := config.MongoDB.Collection(config.AppConfig.MobilidadeVehicleCollection).InsertMany(context.Background(), docs)
	require.NoError(t, err)
}

func TestInspection_SearchBySerial_LowConfidenceAndCaps(t *testing.T) {
	_, _, svc, cleanup := setupInspectionTest(t)
	defer cleanup()
	ctx := context.Background()

	insertRawVehicles(t, inspectionSerialMaxRecords+2, mobilidadeOwnerCPF, func(int) string { return "0000" })
	got, err := svc.SearchBySerial(ctx, "0000")
	require.NoError(t, err)
	assert.True(t, got.Alert.LowConfidence)
	assert.Len(t, got.Records, inspectionSerialMaxRecords, "the list is capped")
	assert.True(t, got.Truncated)
	assert.Equal(t, inspectionSerialMaxRecords+2, got.Alert.ActiveRecords, "the alert counts every registration read")
}

func TestInspection_SearchBySerial_InvalidInput(t *testing.T) {
	_, _, svc, cleanup := setupInspectionTest(t)
	defer cleanup()

	for _, bad := range []string{"", "AB", "AB 12 34", "AB_1234", strings.Repeat("A", 41), "----"} {
		_, err := svc.SearchBySerial(context.Background(), bad)
		assert.ErrorIs(t, err, ErrMobilidadeInvalidInput, "input %q", bad)
	}
}

// explainUsesIndex runs explain on a find and fails unless the winning plan reads the named
// index and does not scan the whole collection.
func explainUsesIndex(t *testing.T, collection string, find bson.D, indexName string) {
	t.Helper()
	cmd := bson.D{
		{Key: "explain", Value: append(bson.D{{Key: "find", Value: collection}}, find...)},
		{Key: "verbosity", Value: "queryPlanner"},
	}
	var res bson.M
	require.NoError(t, config.MongoDB.RunCommand(context.Background(), cmd).Decode(&res))
	raw, err := json.Marshal(res["queryPlanner"])
	require.NoError(t, err)
	plan := string(raw)
	assert.Contains(t, plan, "IXSCAN", "plan: %s", plan)
	assert.Contains(t, plan, indexName, "plan: %s", plan)
	assert.NotContains(t, plan, "COLLSCAN", "plan: %s", plan)
}

func TestInspection_QueriesUseIndexes(t *testing.T) {
	_, _, _, cleanup := setupInspectionTest(t)
	defer cleanup()
	// Enough documents for the planner to prefer an index over a scan.
	insertRawVehicles(t, 200, mobilidadeOtherCPF, func(i int) string { return fmt.Sprintf("FILL-%04d", i) })
	vehicles := config.AppConfig.MobilidadeVehicleCollection
	conductors := config.AppConfig.MobilidadeConductorCollection

	explainUsesIndex(t, vehicles, bson.D{
		{Key: "filter", Value: bson.M{"serial_number_normalized": "AB123XYZ"}},
		{Key: "sort", Value: bson.D{{Key: "created_at", Value: 1}}},
		{Key: "limit", Value: inspectionSerialFetchLimit + 1},
	}, "idx_mobilidade_vehicles_serial_normalized")

	explainUsesIndex(t, vehicles, bson.D{
		{Key: "filter", Value: bson.M{"owner_cpf": mobilidadeOwnerCPF, "deleted_at": nil}},
	}, "idx_mobilidade_vehicles_owner_active")

	explainUsesIndex(t, conductors, bson.D{
		{Key: "filter", Value: bson.M{"conductor_cpf": mobilidadeConductorCPF, "status": models.ConductorStatusAccepted}},
	}, "idx_mobilidade_conductors_cpf_status")

	explainUsesIndex(t, conductors, bson.D{
		{Key: "filter", Value: bson.M{"vehicle_id": bson.M{"$in": bson.A{primitive.NewObjectID()}}, "status": models.ConductorStatusAccepted}},
	}, "idx_mobilidade_conductors_vehicle_status")
}

func TestVehicleService_StoresNormalizedSerialNumber(t *testing.T) {
	vehicleSvc, _, _, cleanup := setupInspectionTest(t)
	defer cleanup()
	ctx := context.Background()

	created := mustCreate(t, vehicleSvc, mobilidadeOwnerCPF, inspectionRequest("  ab-12-cd  "))
	assert.Equal(t, "ab-12-cd", created.SerialNumber, "stored trimmed, as typed")

	var stored models.Vehicle
	require.NoError(t, config.MongoDB.Collection(config.AppConfig.MobilidadeVehicleCollection).
		FindOne(ctx, bson.M{"_id": created.ID}).Decode(&stored))
	assert.Equal(t, "AB12CD", stored.SerialNumberNormalized)

	newSerial := "zz-99-yy"
	_, err := vehicleSvc.UpdateVehicle(ctx, mobilidadeOwnerCPF, created.ID.Hex(), &models.VehicleUpdateRequest{SerialNumber: &newSerial})
	require.NoError(t, err)
	require.NoError(t, config.MongoDB.Collection(config.AppConfig.MobilidadeVehicleCollection).
		FindOne(ctx, bson.M{"_id": created.ID}).Decode(&stored))
	assert.Equal(t, "zz-99-yy", stored.SerialNumber)
	assert.Equal(t, "ZZ99YY", stored.SerialNumberNormalized, "the update keeps the normalized field in sync")

	req := inspectionRequest("bad serial!")
	_, err = vehicleSvc.CreateVehicle(ctx, mobilidadeOwnerCPF, req)
	assert.ErrorIs(t, err, ErrMobilidadeInvalidInput)
}
