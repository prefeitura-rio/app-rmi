package services

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/prefeitura-rio/app-rmi/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

func TestNewPetService(t *testing.T) {
	_ = logging.InitLogger()

	service := NewPetService(nil, logging.GetLogger())

	require.NotNil(t, service)
	assert.NotNil(t, service.logger)
}

func TestNewPetService_WithNilLogger(t *testing.T) {
	service := NewPetService(nil, nil)

	require.NotNil(t, service)
	assert.Nil(t, service.logger)
}

func TestPetService_Structure(t *testing.T) {
	_ = logging.InitLogger()

	service := &PetService{
		database: nil,
		logger:   logging.GetLogger(),
	}

	assert.Nil(t, service.database)
	assert.NotNil(t, service.logger)
}

// Synthetic CPFs (valid check digits, not real people).
const (
	petTestCPFA = "52998224725"
	petTestCPFB = "11144477735"
)

func setupPetRegistrationTest(t *testing.T) *PetService {
	t.Helper()
	if config.MongoDB == nil || config.AppConfig == nil {
		t.Skip("Skipping: MongoDB not initialized")
	}
	_ = logging.InitLogger()

	previousSelf := config.AppConfig.PetsSelfRegisteredCollection
	config.AppConfig.PetsSelfRegisteredCollection = "test_pet_registration_ids"
	t.Cleanup(func() {
		_ = config.MongoDB.Collection(config.AppConfig.PetsSelfRegisteredCollection).Drop(context.Background())
		config.AppConfig.PetsSelfRegisteredCollection = previousSelf
	})

	return NewPetService(config.MongoDB, logging.GetLogger())
}

func newPetRegistrationRequest(name string) *models.PetRegistrationRequest {
	birth := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)
	neutered := true
	return &models.PetRegistrationRequest{
		Name:              name,
		SexAbbreviation:   "F",
		BirthDate:         &birth,
		NeuteredIndicator: &neutered,
		SpeciesName:       "Canina",
		BreedName:         "SRD",
		SizeName:          "Médio",
	}
}

// DEV-852: two registrations in the same second must not collide on _id.
func TestRegisterPet_BackToBackRegistrationsGetDistinctIDs(t *testing.T) {
	service := setupPetRegistrationTest(t)
	ctx := context.Background()

	cpfs := []string{petTestCPFA, petTestCPFA, petTestCPFB, petTestCPFB, petTestCPFA}
	seen := make(map[int]bool, len(cpfs))
	for i, cpf := range cpfs {
		pet, err := service.RegisterPet(ctx, cpf, newPetRegistrationRequest(fmt.Sprintf("Pet %d", i)))
		require.NoError(t, err, "registration %d", i)
		require.NotNil(t, pet.ID)
		id := *pet.ID
		assert.False(t, seen[id], "id %d repeated", id)
		seen[id] = true
		assert.GreaterOrEqual(t, id, minSelfRegisteredPetID)
		assert.Less(t, id, maxSelfRegisteredPetID)

		stored, err := service.GetPetByID(ctx, cpf, id)
		require.NoError(t, err)
		require.NotNil(t, stored.ID)
		assert.Equal(t, id, *stored.ID)
		assert.Equal(t, "self_registered", stored.Source)
	}

	count, err := config.MongoDB.Collection(config.AppConfig.PetsSelfRegisteredCollection).CountDocuments(ctx, bson.M{})
	require.NoError(t, err)
	assert.Equal(t, int64(len(cpfs)), count)
}
