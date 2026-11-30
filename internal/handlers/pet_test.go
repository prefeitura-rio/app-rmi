package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/prefeitura-rio/app-rmi/internal/models"
	"github.com/prefeitura-rio/app-rmi/internal/services"
	"go.mongodb.org/mongo-driver/bson"
)

func setupPetHandlersTest(t *testing.T) (*gin.Engine, func()) {
	// Use the shared MongoDB from common_test.go TestMain
	gin.SetMode(gin.TestMode)

	// Configure test collections
	config.AppConfig.PetCollection = "test_pets"
	config.AppConfig.PetsSelfRegisteredCollection = "test_pets_self_registered"

	ctx := context.Background()
	database := config.MongoDB

	// Initialize global pet service instance
	services.PetServiceInstance = services.NewPetService(database, logging.GetLogger())

	router := gin.New()
	router.GET("/citizen/:cpf/pets", GetPets)
	router.GET("/citizen/:cpf/pets/:pet_id", GetPet)
	router.GET("/citizen/:cpf/pets/stats", GetPetStats)
	router.POST("/citizen/:cpf/pets", RegisterPet)
	router.PATCH("/citizen/:cpf/pets/:pet_id", UpdatePet)
	router.DELETE("/citizen/:cpf/pets/:pet_id", DeletePet)

	// Clean up collections at start to ensure fresh state
	_ = database.Collection(config.AppConfig.PetCollection).Drop(ctx)
	_ = database.Collection(config.AppConfig.PetsSelfRegisteredCollection).Drop(ctx)

	// Cleanup function to drop test collections
	cleanup := func() {
		_ = database.Collection(config.AppConfig.PetCollection).Drop(ctx)
		_ = database.Collection(config.AppConfig.PetsSelfRegisteredCollection).Drop(ctx)
		services.PetServiceInstance = nil
	}

	return router, cleanup
}

func TestGetPets_InvalidCPF(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	tests := []struct {
		name string
		cpf  string
	}{
		{"empty CPF", ""},
		{"invalid format", "12345"},
		{"letters in CPF", "abcdefghijk"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest("GET", "/citizen/"+tt.cpf+"/pets?page=1&per_page=10", nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("GetPets() with %s status = %v, want %v", tt.name, w.Code, http.StatusBadRequest)
			}
		})
	}
}

func TestGetPets_ValidCPF_Empty(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	req, _ := http.NewRequest("GET", "/citizen/03561350712/pets?page=1&per_page=10", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetPets() status = %v, want %v. Response body: %s", w.Code, http.StatusOK, w.Body.String())
	}

	var response models.PaginatedPets
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if response.Pagination.Total != 0 {
		t.Errorf("GetPets() Total = %v, want 0", response.Pagination.Total)
	}
}

func TestGetPets_WithData(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	ctx := context.Background()

	// Insert test pets (using the nested structure expected by the model)
	collection := config.MongoDB.Collection(config.AppConfig.PetCollection)
	pets := []interface{}{
		bson.M{
			"cpf": "03561350712",
			"pet": bson.M{
				"cpf": "03561350712",
				"pet": []bson.M{
					{
						"animal_nome":  "Rex",
						"especie_nome": "dog",
					},
					{
						"animal_nome":  "Mimi",
						"especie_nome": "cat",
					},
				},
			},
		},
	}

	_, err := collection.InsertMany(ctx, pets)
	if err != nil {
		t.Fatalf("Failed to insert pets: %v", err)
	}

	req, _ := http.NewRequest("GET", "/citizen/03561350712/pets?page=1&per_page=10", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetPets() status = %v, want %v", w.Code, http.StatusOK)
	}

	var response models.PaginatedPets
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if response.Pagination.Total != 2 {
		t.Errorf("GetPets() Total = %v, want 2", response.Pagination.Total)
	}

	if len(response.Data) != 2 {
		t.Errorf("GetPets() len(Data) = %v, want 2", len(response.Data))
	}
}

func TestGetPets_InvalidPagination(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	tests := []struct {
		name    string
		page    string
		perPage string
	}{
		{"invalid page", "invalid", "10"},
		{"page zero", "0", "10"},
		{"per_page too large", "1", "101"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest("GET", "/citizen/03561350712/pets?page="+tt.page+"&per_page="+tt.perPage, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("GetPets() with %s status = %v, want %v", tt.name, w.Code, http.StatusBadRequest)
			}
		})
	}
}

func TestGetPet_InvalidCPF(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	req, _ := http.NewRequest("GET", "/citizen/12345/pets/1", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("GetPet() with invalid CPF status = %v, want %v", w.Code, http.StatusBadRequest)
	}
}

func TestGetPet_InvalidPetID(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	tests := []struct {
		name  string
		petID string
	}{
		{"non-numeric ID", "abc"},
		{"empty ID", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest("GET", "/citizen/03561350712/pets/"+tt.petID, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			// Accept 301 (redirect from Gin for empty ID with trailing slash), 400, or 404
			if w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound && w.Code != http.StatusMovedPermanently {
				t.Errorf("GetPet() with %s status = %v, want %v, %v, or %v", tt.name, w.Code, http.StatusBadRequest, http.StatusNotFound, http.StatusMovedPermanently)
			}
		})
	}
}

func TestGetPet_NotFound(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	req, _ := http.NewRequest("GET", "/citizen/03561350712/pets/999", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("GetPet() not found status = %v, want %v", w.Code, http.StatusNotFound)
	}
}

func TestGetPet_Success(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	ctx := context.Background()

	// Insert test pet (using the nested structure expected by the model)
	collection := config.MongoDB.Collection(config.AppConfig.PetCollection)
	pet := bson.M{
		"cpf": "03561350712",
		"pet": bson.M{
			"cpf": "03561350712",
			"pet": []bson.M{
				{
					"id_animal":    1,
					"animal_nome":  "Rex",
					"especie_nome": "dog",
				},
			},
		},
	}

	_, err := collection.InsertOne(ctx, pet)
	if err != nil {
		t.Fatalf("Failed to insert pet: %v", err)
	}

	req, _ := http.NewRequest("GET", "/citizen/03561350712/pets/1", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetPet() status = %v, want %v", w.Code, http.StatusOK)
	}

	var response models.Pet
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if response.Name != "Rex" {
		t.Errorf("GetPet() Name = %v, want Rex", response.Name)
	}
}

func TestGetPetStats_InvalidCPF(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	req, _ := http.NewRequest("GET", "/citizen/12345/pets/stats", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("GetPetStats() with invalid CPF status = %v, want %v", w.Code, http.StatusBadRequest)
	}
}

func TestGetPetStats_Empty(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	req, _ := http.NewRequest("GET", "/citizen/03561350712/pets/stats", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetPetStats() status = %v, want %v", w.Code, http.StatusOK)
	}
}

func TestRegisterPet_InvalidCPF(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	birthDate := time.Now().AddDate(-2, 0, 0) // 2 years old
	pedigreeIndicator := false
	neuteredIndicator := true
	reqBody := models.PetRegistrationRequest{
		Name:               "Rex",
		SpeciesName:        "dog",
		SexAbbreviation:    "M",
		BirthDate:          &birthDate,
		NeuteredIndicator:  &neuteredIndicator,
		BreedName:          "Mixed",
		SizeName:           "Medium",
		PedigreeIndicator:  &pedigreeIndicator,
		MicrochipNumber:    "123456789",
		PedigreeOriginName: "Brazil",
	}

	body, _ := json.Marshal(reqBody)
	req, _ := http.NewRequest("POST", "/citizen/12345/pets", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("RegisterPet() with invalid CPF status = %v, want %v", w.Code, http.StatusBadRequest)
	}
}

func TestRegisterPet_InvalidRequest(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	req, _ := http.NewRequest("POST", "/citizen/03561350712/pets", bytes.NewBuffer([]byte("invalid json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("RegisterPet() with invalid JSON status = %v, want %v", w.Code, http.StatusBadRequest)
	}
}

func TestRegisterPet_NeuteredIndicator(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	const prefix = `{"animal_nome":"Rex","sexo_sigla":"M","nascimento_data":"2020-01-15T00:00:00Z",` +
		`"especie_nome":"Canina","raca_nome":"SRD","porte_nome":"Pequeno"`

	t.Run("false registers a non-neutered pet", func(t *testing.T) {
		req, _ := http.NewRequest("POST", "/citizen/03561350712/pets",
			bytes.NewBufferString(prefix+`,"indicador_castrado":false}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code != http.StatusCreated {
			t.Fatalf("RegisterPet() status = %v, want %v (body: %s)", w.Code, http.StatusCreated, w.Body.String())
		}

		var response models.Pet
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatalf("Failed to unmarshal response: %v", err)
		}
		if response.NeuteredIndicator == nil || *response.NeuteredIndicator {
			t.Fatalf("RegisterPet() indicador_castrado = %v, want false", response.NeuteredIndicator)
		}
		if response.ID == nil {
			t.Fatal("RegisterPet() ID is nil")
		}

		var stored models.SelfRegisteredPet
		err := config.MongoDB.Collection(config.AppConfig.PetsSelfRegisteredCollection).
			FindOne(context.Background(), bson.M{"_id": *response.ID}).Decode(&stored)
		if err != nil {
			t.Fatalf("stored pet not found: %v", err)
		}
		if stored.NeuteredIndicator {
			t.Error("stored indicador_castrado = true, want false")
		}
	})

	for _, tt := range []struct {
		name string
		body string
	}{
		{"missing is rejected", prefix + `}`},
		{"null is rejected", prefix + `,"indicador_castrado":null}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest("POST", "/citizen/03561350712/pets", bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("RegisterPet() status = %v, want %v (body: %s)", w.Code, http.StatusBadRequest, w.Body.String())
			}
		})
	}
}

func TestRegisterPet_Success(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	birthDate := time.Now().AddDate(-2, 0, 0) // 2 years old
	pedigreeIndicator := false
	neuteredIndicator := true
	reqBody := models.PetRegistrationRequest{
		Name:               "Rex",
		SpeciesName:        "dog",
		SexAbbreviation:    "M",
		BirthDate:          &birthDate,
		NeuteredIndicator:  &neuteredIndicator,
		BreedName:          "Mixed",
		SizeName:           "Medium",
		PedigreeIndicator:  &pedigreeIndicator,
		MicrochipNumber:    "123456789",
		PedigreeOriginName: "Brazil",
	}

	body, _ := json.Marshal(reqBody)
	req, _ := http.NewRequest("POST", "/citizen/03561350712/pets", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("RegisterPet() status = %v, want %v (body: %s)", w.Code, http.StatusCreated, w.Body.String())
	}

	var response models.Pet
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if response.Name != "Rex" {
		t.Errorf("RegisterPet() Name = %v, want Rex", response.Name)
	}

	if response.ID == nil {
		t.Error("RegisterPet() ID is nil")
	}
}

func TestRegisterPet_BirthDateOutOfRange(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	tests := []struct {
		name          string
		birthDate     string
		wantErrorText string
	}{
		{name: "future date", birthDate: "2099-01-15T00:00:00Z", wantErrorText: models.ErrPetBirthDateInFuture.Error()},
		{name: "tomorrow", birthDate: time.Now().AddDate(0, 0, 1).UTC().Format(time.RFC3339), wantErrorText: models.ErrPetBirthDateInFuture.Error()},
		{name: "too old", birthDate: "1800-01-01T00:00:00Z", wantErrorText: models.ErrPetBirthDateTooOld.Error()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{"animal_nome":"X","sexo_sigla":"M","nascimento_data":"` + tt.birthDate + `","indicador_castrado":true,"especie_nome":"Canina","raca_nome":"SRD","porte_nome":"Pequeno"}`)
			req, _ := http.NewRequest("POST", "/citizen/03561350712/pets", bytes.NewBuffer(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("RegisterPet() status = %v, want %v (body: %s)", w.Code, http.StatusBadRequest, w.Body.String())
			}

			var response ErrorResponse
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatalf("Failed to unmarshal response: %v", err)
			}
			if response.Error != tt.wantErrorText {
				t.Errorf("RegisterPet() error = %q, want %q", response.Error, tt.wantErrorText)
			}
		})
	}

	count, err := config.MongoDB.Collection(config.AppConfig.PetsSelfRegisteredCollection).CountDocuments(context.Background(), bson.M{"cpf": "03561350712"})
	if err != nil {
		t.Fatalf("CountDocuments() error = %v", err)
	}
	if count != 0 {
		t.Errorf("self-registered pets after rejected requests = %d, want 0", count)
	}
}

const (
	petChangeOwnerCPF = "11144477735"
	petChangeOtherCPF = "52998224725"
)

func petRequest(t *testing.T, router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func registerTestPet(t *testing.T, router *gin.Engine, cpf, name string) int {
	t.Helper()
	birthDate := time.Now().AddDate(-3, 0, 0).UTC().Truncate(time.Second)
	neutered := false
	body, err := json.Marshal(models.PetRegistrationRequest{
		Name:              name,
		SpeciesName:       "cachorro",
		SexAbbreviation:   "F",
		BirthDate:         &birthDate,
		NeuteredIndicator: &neutered,
		BreedName:         "SRD",
		SizeName:          "Médio",
		MicrochipNumber:   "000000000000001",
	})
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}
	w := petRequest(t, router, http.MethodPost, "/citizen/"+cpf+"/pets", string(body))
	if w.Code != http.StatusCreated {
		t.Fatalf("RegisterPet status = %d, want %d (body %s)", w.Code, http.StatusCreated, w.Body.String())
	}
	var pet models.Pet
	if err := json.Unmarshal(w.Body.Bytes(), &pet); err != nil {
		t.Fatalf("decode registered pet: %v", err)
	}
	if pet.ID == nil {
		t.Fatal("registered pet has no id_animal")
	}
	return *pet.ID
}

func getTestPet(t *testing.T, router *gin.Engine, cpf string, petID int) (int, models.Pet) {
	t.Helper()
	w := petRequest(t, router, http.MethodGet, "/citizen/"+cpf+"/pets/"+strconv.Itoa(petID), "")
	var pet models.Pet
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &pet); err != nil {
			t.Fatalf("decode pet: %v", err)
		}
	}
	return w.Code, pet
}

func listTestPets(t *testing.T, router *gin.Engine, cpf string) models.PaginatedPets {
	t.Helper()
	w := petRequest(t, router, http.MethodGet, "/citizen/"+cpf+"/pets?page=1&per_page=10", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GetPets status = %d, want %d (body %s)", w.Code, http.StatusOK, w.Body.String())
	}
	var list models.PaginatedPets
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode pets: %v", err)
	}
	return list
}

func selfRegisteredPetCount(t *testing.T, router *gin.Engine, cpf string) int {
	t.Helper()
	w := petRequest(t, router, http.MethodGet, "/citizen/"+cpf+"/pets/stats", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GetPetStats status = %d, want %d (body %s)", w.Code, http.StatusOK, w.Body.String())
	}
	var stats models.PetStatsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	return stats.SelfRegisteredPetsCount
}

func insertCuratedTestPet(t *testing.T, cpf string, petID int, name string) {
	t.Helper()
	_, err := config.MongoDB.Collection(config.AppConfig.PetCollection).InsertOne(context.Background(), bson.M{
		"cpf": cpf,
		"pet": bson.M{
			"cpf": cpf,
			"pet": []bson.M{{"id_animal": petID, "animal_nome": name, "especie_nome": "gato"}},
		},
	})
	if err != nil {
		t.Fatalf("insert curated pet: %v", err)
	}
}

func TestUpdatePet_ChangeReflectsInNextGet(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	petID := registerTestPet(t, router, petChangeOwnerCPF, "Mel")
	path := "/citizen/" + petChangeOwnerCPF + "/pets/" + strconv.Itoa(petID)

	w := petRequest(t, router, http.MethodPatch, path, `{"animal_nome":"Mel Corrigida","indicador_castrado":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("UpdatePet status = %d, want %d (body %s)", w.Code, http.StatusOK, w.Body.String())
	}
	var updated models.Pet
	if err := json.Unmarshal(w.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated pet: %v", err)
	}
	if updated.Name != "Mel Corrigida" || updated.ID == nil || *updated.ID != petID {
		t.Fatalf("UpdatePet response = %+v, want animal_nome Mel Corrigida and id %d", updated, petID)
	}

	code, pet := getTestPet(t, router, petChangeOwnerCPF, petID)
	if code != http.StatusOK {
		t.Fatalf("GetPet after PATCH status = %d, want %d", code, http.StatusOK)
	}
	if pet.Name != "Mel Corrigida" {
		t.Errorf("GetPet after PATCH animal_nome = %q, want %q", pet.Name, "Mel Corrigida")
	}
	if pet.NeuteredIndicator == nil || !*pet.NeuteredIndicator {
		t.Errorf("GetPet after PATCH indicador_castrado = %v, want true", pet.NeuteredIndicator)
	}
	if pet.SpeciesName != "cachorro" || pet.BreedName != "SRD" || pet.SexAbbreviation != "F" || pet.MicrochipNumber != "000000000000001" {
		t.Errorf("PATCH changed fields it did not send: %+v", pet)
	}
	if pet.Source != "self_registered" {
		t.Errorf("GetPet after PATCH source = %q, want self_registered", pet.Source)
	}

	list := listTestPets(t, router, petChangeOwnerCPF)
	if list.Pagination.Total != 1 || len(list.Data) != 1 || list.Data[0].Name != "Mel Corrigida" {
		t.Errorf("GetPets after PATCH = %+v, want the one pet with the new name", list)
	}
}

func TestDeletePet_RemovesFromGetListAndStats(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	deletedID := registerTestPet(t, router, petChangeOwnerCPF, "Cadastro Errado")
	// RegisterPet derives the id from the current second, so a second POST in the same
	// second collides; the other pet is inserted directly with another id.
	keptID := deletedID + 1
	now := time.Now()
	if _, err := config.MongoDB.Collection(config.AppConfig.PetsSelfRegisteredCollection).InsertOne(context.Background(), models.SelfRegisteredPet{
		ID: keptID, CPF: petChangeOwnerCPF, Name: "Thor", SexAbbreviation: "M", SpeciesName: "cachorro",
		BreedName: "SRD", SizeName: "Grande", Source: "self_registered", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("insert second self-registered pet: %v", err)
	}
	if got := selfRegisteredPetCount(t, router, petChangeOwnerCPF); got != 2 {
		t.Fatalf("self_registered_pets_count before DELETE = %d, want 2", got)
	}

	path := "/citizen/" + petChangeOwnerCPF + "/pets/" + strconv.Itoa(deletedID)
	w := petRequest(t, router, http.MethodDelete, path, "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("DeletePet status = %d, want %d (body %s)", w.Code, http.StatusNoContent, w.Body.String())
	}
	if w.Body.Len() != 0 {
		t.Errorf("DeletePet body = %q, want empty", w.Body.String())
	}

	if code, _ := getTestPet(t, router, petChangeOwnerCPF, deletedID); code != http.StatusNotFound {
		t.Errorf("GetPet after DELETE status = %d, want %d", code, http.StatusNotFound)
	}
	list := listTestPets(t, router, petChangeOwnerCPF)
	if list.Pagination.Total != 1 || len(list.Data) != 1 || list.Data[0].ID == nil || *list.Data[0].ID != keptID {
		t.Errorf("GetPets after DELETE = %+v, want only pet %d", list, keptID)
	}
	if got := selfRegisteredPetCount(t, router, petChangeOwnerCPF); got != 1 {
		t.Errorf("self_registered_pets_count after DELETE = %d, want 1", got)
	}

	w = petRequest(t, router, http.MethodDelete, path, "")
	if w.Code != http.StatusNotFound {
		t.Errorf("repeated DeletePet status = %d, want %d", w.Code, http.StatusNotFound)
	}
	w = petRequest(t, router, http.MethodPatch, path, `{"animal_nome":"Volta"}`)
	if w.Code != http.StatusNotFound {
		t.Errorf("UpdatePet of a deleted pet status = %d, want %d", w.Code, http.StatusNotFound)
	}
	if got := selfRegisteredPetCount(t, router, petChangeOwnerCPF); got != 1 {
		t.Errorf("self_registered_pets_count after repeated DELETE = %d, want 1", got)
	}
}

func TestUpdateDeletePet_PetOfAnotherCPFIsNotFound(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	petID := registerTestPet(t, router, petChangeOwnerCPF, "Luna")
	otherPath := "/citizen/" + petChangeOtherCPF + "/pets/" + strconv.Itoa(petID)

	if w := petRequest(t, router, http.MethodPatch, otherPath, `{"animal_nome":"Roubada"}`); w.Code != http.StatusNotFound {
		t.Errorf("UpdatePet with another CPF status = %d, want %d", w.Code, http.StatusNotFound)
	}
	if w := petRequest(t, router, http.MethodDelete, otherPath, ""); w.Code != http.StatusNotFound {
		t.Errorf("DeletePet with another CPF status = %d, want %d", w.Code, http.StatusNotFound)
	}

	code, pet := getTestPet(t, router, petChangeOwnerCPF, petID)
	if code != http.StatusOK || pet.Name != "Luna" {
		t.Errorf("owner's pet after other CPF PATCH/DELETE = %d %+v, want 200 with animal_nome Luna", code, pet)
	}
	if got := selfRegisteredPetCount(t, router, petChangeOwnerCPF); got != 1 {
		t.Errorf("owner self_registered_pets_count = %d, want 1", got)
	}
}

func TestUpdateDeletePet_CuratedPetIsNotModified(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	insertCuratedTestPet(t, petChangeOwnerCPF, 7, "Oficial")
	path := "/citizen/" + petChangeOwnerCPF + "/pets/7"

	if w := petRequest(t, router, http.MethodPatch, path, `{"animal_nome":"Trocado"}`); w.Code != http.StatusConflict {
		t.Errorf("UpdatePet of a curated pet status = %d, want %d (body %s)", w.Code, http.StatusConflict, w.Body.String())
	}
	if w := petRequest(t, router, http.MethodDelete, path, ""); w.Code != http.StatusConflict {
		t.Errorf("DeletePet of a curated pet status = %d, want %d (body %s)", w.Code, http.StatusConflict, w.Body.String())
	}

	code, pet := getTestPet(t, router, petChangeOwnerCPF, 7)
	if code != http.StatusOK || pet.Name != "Oficial" || pet.Source != "curated" {
		t.Errorf("curated pet after PATCH/DELETE = %d %+v, want 200 with animal_nome Oficial and source curated", code, pet)
	}

	otherPath := "/citizen/" + petChangeOtherCPF + "/pets/7"
	if w := petRequest(t, router, http.MethodDelete, otherPath, ""); w.Code != http.StatusNotFound {
		t.Errorf("DeletePet of another CPF's curated pet status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestUpdatePet_InvalidInput(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	petID := registerTestPet(t, router, petChangeOwnerCPF, "Bidu")
	path := "/citizen/" + petChangeOwnerCPF + "/pets/" + strconv.Itoa(petID)
	future := time.Now().AddDate(0, 0, 2).UTC().Format(time.RFC3339)

	cases := []struct {
		name string
		path string
		body string
		want int
	}{
		{"invalid CPF", "/citizen/12345/pets/" + strconv.Itoa(petID), `{"animal_nome":"X"}`, http.StatusBadRequest},
		{"non numeric pet id", "/citizen/" + petChangeOwnerCPF + "/pets/abc", `{"animal_nome":"X"}`, http.StatusBadRequest},
		{"malformed JSON", path, `{"animal_nome":`, http.StatusBadRequest},
		{"no field", path, `{}`, http.StatusBadRequest},
		{"only null fields", path, `{"animal_nome":null}`, http.StatusBadRequest},
		{"blank animal_nome", path, `{"animal_nome":"   "}`, http.StatusBadRequest},
		{"blank especie_nome", path, `{"especie_nome":""}`, http.StatusBadRequest},
		{"invalid sexo_sigla", path, `{"sexo_sigla":"X"}`, http.StatusBadRequest},
		{"birth date in the future", path, `{"nascimento_data":"` + future + `"}`, http.StatusBadRequest},
		{"birth date too old", path, `{"nascimento_data":"1900-01-01T00:00:00Z"}`, http.StatusBadRequest},
		{"wrong type", path, `{"indicador_castrado":"sim"}`, http.StatusBadRequest},
		{"unknown pet", "/citizen/" + petChangeOwnerCPF + "/pets/123", `{"animal_nome":"X"}`, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := petRequest(t, router, http.MethodPatch, tc.path, tc.body)
			if w.Code != tc.want {
				t.Errorf("UpdatePet status = %d, want %d (body %s)", w.Code, tc.want, w.Body.String())
			}
		})
	}

	code, pet := getTestPet(t, router, petChangeOwnerCPF, petID)
	if code != http.StatusOK || pet.Name != "Bidu" || pet.SexAbbreviation != "F" {
		t.Errorf("pet after rejected PATCHes = %d %+v, want it unchanged", code, pet)
	}
}

func TestDeletePet_InvalidInput(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()

	cases := []struct {
		name string
		path string
		want int
	}{
		{"invalid CPF", "/citizen/12345/pets/1", http.StatusBadRequest},
		{"non numeric pet id", "/citizen/" + petChangeOwnerCPF + "/pets/abc", http.StatusBadRequest},
		{"unknown pet", "/citizen/" + petChangeOwnerCPF + "/pets/1", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := petRequest(t, router, http.MethodDelete, tc.path, "")
			if w.Code != tc.want {
				t.Errorf("DeletePet status = %d, want %d (body %s)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func TestUpdateDeletePet_ServiceUnavailable(t *testing.T) {
	router, cleanup := setupPetHandlersTest(t)
	defer cleanup()
	services.PetServiceInstance = nil

	path := "/citizen/" + petChangeOwnerCPF + "/pets/1"
	if w := petRequest(t, router, http.MethodPatch, path, `{"animal_nome":"X"}`); w.Code != http.StatusInternalServerError {
		t.Errorf("UpdatePet without service status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
	if w := petRequest(t, router, http.MethodDelete, path, ""); w.Code != http.StatusInternalServerError {
		t.Errorf("DeletePet without service status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
}
