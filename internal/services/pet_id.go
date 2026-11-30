package services

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"

	"go.mongodb.org/mongo-driver/mongo"
)

// Self-registered pet ids (the _id of pets_self_registered, exposed as id_animal) are
// drawn at random from [minSelfRegisteredPetID, maxSelfRegisteredPetID). The floor sits
// far above the ids of the curated registry and above the ids the API generated before
// DEV-852 (twice the Unix second, about 3.6e9); the ceiling is 2^53, so the id is an
// exact integer in JSON for JavaScript clients.
const (
	minSelfRegisteredPetID = 1 << 40
	maxSelfRegisteredPetID = 1 << 53
	// petIDInsertAttempts bounds the retries when a drawn id is already taken.
	petIDInsertAttempts = 5
)

var petIDSpan = big.NewInt(maxSelfRegisteredPetID - minSelfRegisteredPetID)

// errPetIDExhausted is returned when every attempt drew an id that was already taken.
var errPetIDExhausted = errors.New("no free pet id after retries")

// newSelfRegisteredPetID draws a pet id uniformly from the self-registered range.
func newSelfRegisteredPetID() (int, error) {
	n, err := rand.Int(rand.Reader, petIDSpan)
	if err != nil {
		return 0, fmt.Errorf("failed to generate pet id: %w", err)
	}
	return minSelfRegisteredPetID + int(n.Int64()), nil
}

// insertWithNewPetID calls insert with ids from newID until one is not a duplicate
// key, up to petIDInsertAttempts times, and returns the id that was stored. Any other
// insert error is returned as is.
func insertWithNewPetID(ctx context.Context, newID func() (int, error), insert func(ctx context.Context, id int) error) (int, error) {
	for attempt := 1; attempt <= petIDInsertAttempts; attempt++ {
		id, err := newID()
		if err != nil {
			return 0, err
		}
		err = insert(ctx, id)
		if err == nil {
			return id, nil
		}
		if !mongo.IsDuplicateKeyError(err) {
			return 0, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, ctxErr
		}
	}
	return 0, errPetIDExhausted
}
