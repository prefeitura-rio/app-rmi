package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestBackfill(t *testing.T) {
	uri := os.Getenv("MONGODB_URI")
	if uri == "" {
		uri = "mongodb://localhost:27017"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = client.Disconnect(ctx) }()

	coll := client.Database("rmi_test").Collection("test_backfill_serial_normalized")
	require.NoError(t, coll.Drop(ctx))
	defer func() { _ = coll.Drop(ctx) }()

	deleted := time.Now().UTC()
	docs := []interface{}{
		bson.M{"_id": primitive.NewObjectID(), "serial_number": "ab-123"},
		bson.M{"_id": primitive.NewObjectID(), "serial_number": " Cd 45-6 "},
		// A soft-deleted vehicle is history for the inspection: it is backfilled too.
		bson.M{"_id": primitive.NewObjectID(), "serial_number": "ef-789", "deleted_at": deleted},
		// Already filled: left alone (even if it looks stale).
		bson.M{"_id": primitive.NewObjectID(), "serial_number": "gh-1", "serial_number_normalized": "KEEP"},
		// Nothing left after normalizing: set to "" so it is not picked again.
		bson.M{"_id": primitive.NewObjectID(), "serial_number": "---"},
	}
	// More than one batch.
	for i := 0; i < batchSize+10; i++ {
		docs = append(docs, bson.M{"_id": primitive.NewObjectID(), "serial_number": "bulk-0001"})
	}
	_, err = coll.InsertMany(ctx, docs)
	require.NoError(t, err)

	updated, err := backfill(ctx, coll)
	require.NoError(t, err)
	assert.EqualValues(t, len(docs)-1, updated)

	normalized := func(serial string) []string {
		cur, err := coll.Find(ctx, bson.M{"serial_number": serial})
		require.NoError(t, err)
		var rows []struct {
			N string `bson:"serial_number_normalized"`
		}
		require.NoError(t, cur.All(ctx, &rows))
		out := make([]string, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.N)
		}
		return out
	}
	assert.Equal(t, []string{"AB123"}, normalized("ab-123"))
	assert.Equal(t, []string{"CD456"}, normalized(" Cd 45-6 "))
	assert.Equal(t, []string{"EF789"}, normalized("ef-789"))
	assert.Equal(t, []string{"KEEP"}, normalized("gh-1"))
	assert.Equal(t, []string{""}, normalized("---"))

	missing, err := coll.CountDocuments(ctx, bson.M{"serial_number_normalized": bson.M{"$exists": false}})
	require.NoError(t, err)
	assert.Zero(t, missing)

	// Idempotent: a second run has nothing to do.
	updated, err = backfill(ctx, coll)
	require.NoError(t, err)
	assert.Zero(t, updated)
}
