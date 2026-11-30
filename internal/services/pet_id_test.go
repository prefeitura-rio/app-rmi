package services

import (
	"context"
	"errors"
	"testing"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

func duplicatePetIDError() error {
	return mongo.WriteException{WriteErrors: []mongo.WriteError{{Code: 11000, Message: "E11000 duplicate key error"}}}
}

func sequencePetIDs(ids ...int) func() (int, error) {
	i := 0
	return func() (int, error) {
		id := ids[i]
		i++
		return id, nil
	}
}

func TestNewSelfRegisteredPetID_RangeAndUniqueness(t *testing.T) {
	const draws = 10000
	seen := make(map[int]bool, draws)
	for i := 0; i < draws; i++ {
		id, err := newSelfRegisteredPetID()
		require.NoError(t, err)
		require.GreaterOrEqual(t, id, minSelfRegisteredPetID)
		require.Less(t, id, maxSelfRegisteredPetID)
		require.False(t, seen[id], "id %d drawn twice", id)
		seen[id] = true
	}
	// The ids the API generated before DEV-852 (twice the Unix second) stay below the range.
	assert.Less(t, 2*4102444800, minSelfRegisteredPetID) // 2100-01-01
	// The ceiling is the largest exact integer of a JSON number in JavaScript, plus one.
	assert.Equal(t, 1<<53, maxSelfRegisteredPetID)
}

func TestInsertWithNewPetID_RetriesOnDuplicateKey(t *testing.T) {
	var tried []int
	id, err := insertWithNewPetID(context.Background(), sequencePetIDs(10, 20, 30), func(_ context.Context, id int) error {
		tried = append(tried, id)
		if id < 30 {
			return duplicatePetIDError()
		}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 30, id)
	assert.Equal(t, []int{10, 20, 30}, tried)
}

func TestInsertWithNewPetID_StopsAfterMaxAttempts(t *testing.T) {
	calls := 0
	_, err := insertWithNewPetID(context.Background(), sequencePetIDs(1, 2, 3, 4, 5, 6), func(context.Context, int) error {
		calls++
		return duplicatePetIDError()
	})
	require.ErrorIs(t, err, errPetIDExhausted)
	assert.Equal(t, petIDInsertAttempts, calls)
}

func TestInsertWithNewPetID_ReturnsOtherErrorsWithoutRetry(t *testing.T) {
	boom := errors.New("connection refused")
	calls := 0
	_, err := insertWithNewPetID(context.Background(), sequencePetIDs(1, 2), func(context.Context, int) error {
		calls++
		return boom
	})
	require.ErrorIs(t, err, boom)
	assert.Equal(t, 1, calls)
}

func TestInsertWithNewPetID_ReturnsGeneratorError(t *testing.T) {
	genErr := errors.New("entropy unavailable")
	_, err := insertWithNewPetID(context.Background(), func() (int, error) { return 0, genErr }, func(context.Context, int) error {
		t.Fatal("insert must not run without an id")
		return nil
	})
	require.ErrorIs(t, err, genErr)
}

func TestInsertWithNewPetID_StopsWhenContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	_, err := insertWithNewPetID(ctx, sequencePetIDs(1, 2, 3), func(context.Context, int) error {
		calls++
		cancel()
		return duplicatePetIDError()
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, calls)
}

// A self-registered pet whose id collides with the one already stored is retried with
// another id, end to end against MongoDB.
func TestRegisterPet_TakenIDIsRetried(t *testing.T) {
	service := setupPetRegistrationTest(t)
	ctx := context.Background()

	first, err := service.RegisterPet(ctx, petTestCPFA, newPetRegistrationRequest("Primeiro"))
	require.NoError(t, err)
	takenID := *first.ID

	collection := config.MongoDB.Collection(config.AppConfig.PetsSelfRegisteredCollection)
	var tried []int
	storedID, err := insertWithNewPetID(ctx, sequencePetIDs(takenID, takenID+1), func(ctx context.Context, id int) error {
		tried = append(tried, id)
		_, insertErr := collection.InsertOne(ctx, bson.M{"_id": id, "cpf": petTestCPFB})
		return insertErr
	})
	require.NoError(t, err)
	assert.Equal(t, takenID+1, storedID)
	assert.Equal(t, []int{takenID, takenID + 1}, tried)
}
